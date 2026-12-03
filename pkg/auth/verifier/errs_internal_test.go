package verifier

import (
	"context"
	"encoding/base64"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jwt"
)

func TestVerify_ReasonsAreReportedInternally(t *testing.T) {
	t.Parallel()
	priv, pub := newRSAKeys(t, "kid-1")
	var body atomic.Value
	body.Store(jwksJSON(t, pub))
	srv := jwksServer(t, &body)
	reg := registryForServer(t, srv.URL, []string{algRS256}, time.Second)

	expired := signRS256(t, priv, func(b *jwt.Builder) *jwt.Builder {
		return standardClaims(b, testIssuer, testAudience).Expiration(time.Now().Add(-time.Hour))
	})
	wrongAud := signRS256(t, priv, func(b *jwt.Builder) *jwt.Builder {
		return standardClaims(b, testIssuer, "api://other")
	})
	unknownIss := signRS256(t, priv, func(b *jwt.Builder) *jwt.Builder {
		return standardClaims(b, "https://evil.example.com", testAudience)
	})

	tests := map[string]struct {
		token string
		want  Reason
	}{
		"malformed":      {"not-a-jwt", ReasonMalformed},
		"expired":        {expired, ReasonExpired},
		"wrong audience": {wrongAud, ReasonAudience},
		"unknown issuer": {unknownIss, ReasonUnknownIssuer},
	}
	for name, tc := range tests {
		_, err := reg.Verify(context.Background(), tc.token)
		testza.AssertNotNil(t, err, name)
		testza.AssertEqual(t, tc.want, ReasonOf(err), name)
		// The wire error stays opaque.
		testza.AssertEqual(t, apperrors.CodeUnauthenticated, apperrors.FromError(err).Code, name)
		testza.AssertEqual(t, unauthenticatedMessage, apperrors.FromError(err).Message, name)
	}
}

// A rejection is logged with its cause, and jwx quotes the token in its
// errors (a claim's value, the header's key ID), so none of that text may be
// in the chain: only the reason and a fixed phrase.
func TestVerify_RejectionNeverQuotesTheToken(t *testing.T) {
	t.Parallel()
	const marker = "SECRET"

	priv, pub := newRSAKeys(t, "kid-1")
	forged, _ := newRSAKeys(t, "kid-1")
	unknownKey, _ := newRSAKeys(t, marker+"-kid")
	var body atomic.Value
	body.Store(jwksJSON(t, pub))
	srv := jwksServer(t, &body)
	reg := registryForServer(t, srv.URL, []string{algRS256}, time.Second)

	staticKey := []byte("0123456789abcdef0123456789abcdef")
	st := *reg.state.Load()
	st.staticKey = &staticVerifier{secret: staticKey, audience: []string{testAudience}}
	reg.state.Store(&st)

	claims := func(b *jwt.Builder) *jwt.Builder {
		return standardClaims(b, testIssuer, testAudience).Subject(marker+"-sub").Claim("note", marker)
	}
	enc := base64.RawURLEncoding.EncodeToString
	parts := strings.Split(signRS256(t, priv, claims), ".")
	payload := func(json string) string { return parts[0] + "." + enc([]byte(json)) + "." + parts[2] }

	type edit = func(*jwt.Builder) *jwt.Builder
	issued := func(key jwk.Key, e edit) string {
		return signRS256(t, key, func(b *jwt.Builder) *jwt.Builder { return e(claims(b)) })
	}
	static := func(key []byte, aud string, e edit) string {
		return signHS256(t, key, func(b *jwt.Builder) *jwt.Builder { return e(standardClaims(b, marker, aud)) })
	}

	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	asIs := func(b *jwt.Builder) *jwt.Builder { return b }
	expired := func(b *jwt.Builder) *jwt.Builder { return b.Expiration(past) }
	early := func(b *jwt.Builder) *jwt.Builder { return b.NotBefore(future) }
	postdated := func(b *jwt.Builder) *jwt.Builder { return b.IssuedAt(future) }
	otherAudience := func(b *jwt.Builder) *jwt.Builder { return b.Audience([]string{marker}) }

	tests := map[string]struct {
		token  string
		reason Reason
		detail error
	}{
		"not a jwt":         {marker + "-not-a-jwt", ReasonMalformed, nil},
		"payload not json":  {payload(marker), ReasonMalformed, nil},
		"broken json":       {payload(`{"iss":"` + marker + `", "sub": ` + marker), ReasonMalformed, nil},
		"mistyped claim":    {payload(`{"iss":"` + testIssuer + `","exp":"` + marker + `"}`), ReasonMalformed, nil},
		"forged signature":  {issued(forged, asIs), ReasonInvalid, errSignature},
		"unknown key id":    {issued(unknownKey, asIs), ReasonInvalid, errSignature},
		"expired":           {issued(priv, expired), ReasonExpired, nil},
		"not yet valid":     {issued(priv, early), ReasonInvalid, errNotYetValid},
		"issued in future":  {issued(priv, postdated), ReasonInvalid, errIssuedAt},
		"wrong audience":    {issued(priv, otherAudience), ReasonAudience, nil},
		"static signature":  {static([]byte("another-key-another-key-another-1"), testAudience, asIs), ReasonInvalid, errSignature},
		"static audience":   {static(staticKey, marker, asIs), ReasonInvalid, errAudience},
		"static expired":    {static(staticKey, testAudience, expired), ReasonInvalid, errExpired},
		"static bad claims": {static(staticKey, testAudience, early), ReasonInvalid, errNotYetValid},
	}

	for name, tt := range tests {
		_, err := reg.Verify(t.Context(), tt.token)
		testza.AssertEqual(t, tt.reason, ReasonOf(err), name)

		var r *rejection
		testza.AssertTrue(t, stderrors.As(err, &r), name)
		testza.AssertEqual(t, tt.detail, r.cause, name)

		var logged strings.Builder
		slog.New(slog.NewJSONHandler(&logged, nil)).Error("request failed", slog.Any("error", err))
		testza.AssertContains(t, logged.String(), `"cause":"token rejected: `+string(tt.reason), name)

		for chained := err; chained != nil; chained = stderrors.Unwrap(chained) {
			testza.AssertFalse(t, strings.Contains(chained.Error(), marker), name+": "+chained.Error())
		}
		testza.AssertFalse(t, strings.Contains(logged.String(), marker), name+": "+logged.String())
	}
}

func TestVerify_TokenTypeEnforcedWhenConfigured(t *testing.T) {
	t.Parallel()
	priv, pub := newRSAKeys(t, "kid-1")
	var body atomic.Value
	body.Store(jwksJSON(t, pub))
	srv := jwksServer(t, &body)

	reg := &Registry{}
	issuers := buildIssuers(context.Background(), []IssuerConfig{{
		Issuer: testIssuer, Audience: []string{testAudience}, JWKSURL: srv.URL,
		Algorithms: []string{algRS256}, TokenType: "Bearer",
	}})
	reg.state.Store(&registryState{issuers: issuers})

	refresh := signRS256(t, priv, func(b *jwt.Builder) *jwt.Builder {
		return standardClaims(b, testIssuer, testAudience).Claim("typ", "Refresh")
	})
	_, err := reg.Verify(context.Background(), refresh)
	testza.AssertEqual(t, ReasonTokenType, ReasonOf(err))

	bearer := signRS256(t, priv, func(b *jwt.Builder) *jwt.Builder {
		return standardClaims(b, testIssuer, testAudience).Claim("typ", "Bearer").Claim("sid", "sess-1")
	})
	p, err := reg.Verify(context.Background(), bearer)
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "sess-1", p.Session)
	testza.AssertEqual(t, bearer, p.Raw.Reveal())
}

func TestRawToken_NeverPrinted(t *testing.T) {
	t.Parallel()
	raw := RawToken("eyJhbGciOi.secret.payload")

	var buf strings.Builder
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", slog.Any("token", raw), slog.Any("p", &Principal{Raw: raw}))
	b, err := json.Marshal(raw)
	testza.AssertNoError(t, err)

	for _, s := range []string{buf.String(), string(b), fmt.Sprint(raw), fmt.Sprintf("%v %+v %#v %s %q", raw, raw, raw, raw, raw)} {
		testza.AssertFalse(t, strings.Contains(s, "secret"), s)
	}
}

func TestLazyJWKS_StartsWithKeycloakDownAndRecovers(t *testing.T) {
	t.Parallel()
	priv, pub := newRSAKeys(t, "kid-1")
	var body atomic.Value
	body.Store([]byte("not json")) // endpoint "down"
	srv := jwksServer(t, &body)

	reg := registryForServer(t, srv.URL, []string{algRS256}, time.Minute)
	token := signRS256(t, priv, func(b *jwt.Builder) *jwt.Builder { return standardClaims(b, testIssuer, testAudience) })

	_, err := reg.Verify(context.Background(), token)
	testza.AssertEqual(t, ReasonKeysUnavailable, ReasonOf(err))
	testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.FromError(err).Code)
	testza.AssertNotNil(t, reg.Ready(context.Background()))

	body.Store(jwksJSON(t, pub))
	_, err = reg.Verify(context.Background(), token)
	testza.AssertNoError(t, err)
	testza.AssertNil(t, reg.Ready(context.Background()))

	// Later refresh failures keep the cached keys.
	body.Store([]byte("not json"))
	_, err = reg.Verify(context.Background(), token)
	testza.AssertNoError(t, err)
	testza.AssertNil(t, reg.Ready(context.Background()))
}

func TestGuards_ProductionProfile(t *testing.T) {
	t.Parallel()

	tests := map[string]Config{
		"no issuers":  {},
		"http issuer": {Issuers: []IssuerConfig{{Issuer: "http://kc/realms/x", Audience: []string{"a"}, Algorithms: []string{algRS256}}}},
		"http jwks url": {
			Issuers: []IssuerConfig{{Issuer: "https://kc/realms/x", JWKSURL: "http://kc/jwks", Audience: []string{"a"}, Algorithms: []string{algRS256}}},
		},
		"static key": {
			Issuers:   []IssuerConfig{{Issuer: "https://kc/realms/x", JWKSURL: "https://kc/jwks", Audience: []string{"a"}, Algorithms: []string{algRS256}}},
			StaticKey: StaticKey{Secret: "s", Profiles: []string{"prod"}},
		},
	}
	for name, cfg := range tests {
		h := testkit.NewHarness(t)
		lakta.ProvideValue(h.Ctx(), config.Profile(""))
		m := &Module{config: cfg}
		err := lakta.InitModule(h.Ctx(), m)
		testza.AssertNotNil(t, err, name)
		_ = m.Shutdown(context.Background())
	}
}

func TestGuards_DevProfileAllowsHTTP(t *testing.T) {
	t.Parallel()
	h := testkit.NewHarness(t)
	lakta.ProvideValue(h.Ctx(), config.Profile("dev"))
	m := &Module{
		config: Config{
			Issuers: []IssuerConfig{
				{Issuer: "http://kc/realms/x", JWKSURL: httpJWKSURL, Audience: []string{"a"}, Algorithms: []string{algRS256}},
			},
		},
	}
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
}
