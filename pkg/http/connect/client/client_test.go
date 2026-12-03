package connectclient_test

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/auth/spiffe/spiffetest"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	"github.com/Vilsol/lakta/pkg/config"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	connectclient "github.com/Vilsol/lakta/pkg/http/connect/client"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	procedure       = "/test.Svc/Echo"
	streamProcedure = "/test.Svc/Stream"
	chatProcedure   = "/test.Svc/Chat"
	requestID       = "0195f2c4-7a3e-7c1b-9d2f-3b6a5e4d2c10"
)

type downstream struct {
	calls  atomic.Int32
	header atomic.Value // http.Header of the last call
	fail   connect.Code
	answer func(ctx context.Context) error // takes precedence over fail
}

// failure is what a call is answered with; nil is success.
func (d *downstream) failure(ctx context.Context) error {
	switch {
	case d.answer != nil:
		return d.answer(ctx)
	case d.fail != 0:
		return connect.NewError(d.fail, errSecret)
	default:
		return nil
	}
}

func (d *downstream) handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle(procedure, connect.NewUnaryHandler(
		procedure,
		func(ctx context.Context, req *connect.Request[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
			d.calls.Add(1)
			d.header.Store(req.Header().Clone())
			if err := d.failure(ctx); err != nil {
				return nil, err
			}
			return connect.NewResponse(wrapperspb.String("ok")), nil
		},
	))
	mux.Handle(streamProcedure, connect.NewServerStreamHandler(
		streamProcedure,
		func(ctx context.Context, req *connect.Request[wrapperspb.StringValue], stream *connect.ServerStream[wrapperspb.StringValue]) error {
			d.calls.Add(1)
			d.header.Store(req.Header().Clone())
			if err := d.failure(ctx); err != nil {
				return err
			}
			return stream.Send(wrapperspb.String("ok"))
		},
	))
	mux.Handle(chatProcedure, connect.NewBidiStreamHandler(
		chatProcedure,
		func(ctx context.Context, stream *connect.BidiStream[wrapperspb.StringValue, wrapperspb.StringValue]) error {
			d.calls.Add(1)
			if _, err := stream.Receive(); err != nil {
				return err //nolint:wrapcheck // the test asserts on the raw error
			}
			if err := d.failure(ctx); err != nil {
				return err
			}
			return stream.Send(wrapperspb.String("ok"))
		},
	))
	return mux
}

func (d *downstream) last() http.Header {
	h, _ := d.header.Load().(http.Header)
	return h
}

type env struct {
	api    *spiffetest.WorkloadAPI
	down   *downstream
	server *httptest.Server
}

func newEnv(t *testing.T, serverPath string) *env {
	t.Helper()
	api := spiffetest.New(t, "errs.test", "caller")
	d := &downstream{}
	srv := httptest.NewUnstartedServer(d.handler())
	srv.EnableHTTP2 = true
	srv.TLS = api.Issue(serverPath).ServerTLS()
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return &env{api: api, down: d, server: srv}
}

func (e *env) client(t *testing.T, opts ...connectclient.Option) *connectclient.Client {
	t.Helper()
	return e.clientIn(t, testkit.NewHarness(t), opts...)
}

// clientIn initializes a client module against h, whose DI the slot
// constructors resolve their parameters from.
func (e *env) clientIn(t *testing.T, h *testkit.Harness, opts ...connectclient.Option) *connectclient.Client {
	t.Helper()
	m := e.module(opts...)
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	return m.Client()
}

func (e *env) module(opts ...connectclient.Option) *connectclient.Module {
	caller := e.api.Issue("caller")
	return connectclient.NewModule(append([]connectclient.Option{
		func(c *connectclient.Config) {
			c.BaseURL = e.server.URL
		},
		connectclient.WithTLSProvider(func(context.Context) (*tls.Config, error) {
			return caller.ClientTLS(e.api.ID("server")), nil
		}),
	}, opts...)...)
}

func call(ctx context.Context, c *connectclient.Client) error {
	_, err := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](c.HTTPClient(), c.BaseURL()+procedure, c.Options()...).
		CallUnary(ctx, connect.NewRequest(wrapperspb.String("hi")))
	return err //nolint:wrapcheck // tests inspect the raw error
}

func callStream(ctx context.Context, c *connectclient.Client) error {
	stream, err := connect.NewClient[wrapperspb.StringValue, wrapperspb.StringValue](c.HTTPClient(), c.BaseURL()+streamProcedure, c.Options()...).
		CallServerStream(ctx, connect.NewRequest(wrapperspb.String("hi")))
	if err != nil {
		return err //nolint:wrapcheck // tests inspect the raw error
	}
	for stream.Receive() {
	}
	err = stream.Err()
	_ = stream.Close()
	return err //nolint:wrapcheck // tests inspect the raw error
}

func userCtx(t *testing.T, raw string) context.Context {
	t.Helper()
	return verifier.ContextWithPrincipal(t.Context(), &verifier.Principal{Subject: "u-1", Raw: verifier.RawToken(raw)})
}

func TestAsUser_ForwardsInboundToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	testza.AssertNil(t, call(connectclient.AsUser(userCtx(t, "user-token")), e.client(t)))
	testza.AssertEqual(t, "Bearer user-token", e.down.last().Get("Authorization"))
}

func TestAsUser_WithoutTokenFailsBeforeDialing(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	err := call(connectclient.AsUser(t.Context()), e.client(t))
	testza.AssertEqual(t, apperrors.CodeUnauthenticated, apperrors.CodeOf(err), "whoever called this service sent no user token")
	testza.AssertEqual(t, apperrors.CodeUnauthenticated, apperrors.CodeOf(callStream(connectclient.AsUser(t.Context()), e.client(t))))
	testza.AssertEqual(t, int32(0), e.down.calls.Load())
}

func TestNoCredentialMode_FailsBeforeDialing(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	testza.AssertNotNil(t, call(t.Context(), e.client(t)))
	testza.AssertEqual(t, int32(0), e.down.calls.Load())
}

func TestWithToken_UsesGivenToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	testza.AssertNil(t, call(connectclient.WithToken(t.Context(), "smoke"), e.client(t)))
	testza.AssertEqual(t, "Bearer smoke", e.down.last().Get("Authorization"))
}

func TestAsService_UsesClientCredentials(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	var gotSecret atomic.Value
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		_, secret, _ := r.BasicAuth()
		gotSecret.Store(secret)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"svc-token","token_type":"Bearer","expires_in":300}`))
	}))
	t.Cleanup(tokenSrv.Close)

	secretFile := filepath.Join(t.TempDir(), "secret")
	testza.AssertNil(t, os.WriteFile(secretFile, []byte("s3cret\n"), 0o600))

	c := e.client(t, connectclient.WithClientCredentials(tokenSrv.URL, "tmplsvc", secretFile))
	testza.AssertNil(t, call(connectclient.AsService(t.Context()), c))
	testza.AssertEqual(t, "Bearer svc-token", e.down.last().Get("Authorization"))
	testza.AssertEqual(t, "s3cret", gotSecret.Load())
}

func TestPropagatesRequestIDAndVerifiedClientIP(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	ctx := connectmod.WithClientIP(userCtx(t, "tok"), netip.MustParseAddr("203.0.113.9"))
	ctx = lakta.WithRequestID(ctx, requestID)
	testza.AssertNil(t, call(connectclient.AsUser(ctx), e.client(t)))
	testza.AssertEqual(t, "203.0.113.9", e.down.last().Get("X-Client-IP"))
	testza.AssertEqual(t, requestID, e.down.last().Get(connectmod.RequestIDHeader))
}

func TestDeadlineCappedAtMax(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	testza.AssertNil(t, call(connectclient.WithToken(t.Context(), "t"), e.client(t, func(c *connectclient.Config) { c.MaxDeadline = 2 * time.Second })))

	ms, err := strconv.Atoi(e.down.last().Get("Connect-Timeout-Ms"))
	testza.AssertNil(t, err)
	testza.AssertTrue(t, ms > 0 && ms <= 2000, ms)
}

func TestDownstreamErrorNotPassedThrough(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	e.down.fail = connect.CodeNotFound

	err := call(connectclient.WithToken(t.Context(), "t"), e.client(t))
	app := apperrors.FromError(err)
	testza.AssertEqual(t, apperrors.CodeInternal, app.Code)
	testza.AssertNotContains(t, app.Message, errSecret.Error())
	testza.AssertEqual(t, apperrors.CodeNotFound, apperrors.DownstreamCode(err))

	e.down.fail = connect.CodeUnavailable
	err = call(connectclient.WithToken(t.Context(), "t"), e.client(t))
	testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.FromError(err).Code)
}

func TestImpostorServerRejected(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "impostor")
	testza.AssertNotNil(t, call(connectclient.WithToken(t.Context(), "t"), e.client(t)))
	testza.AssertEqual(t, int32(0), e.down.calls.Load())
}

func TestInit_TLSProviderRequiresHTTPS(t *testing.T) {
	t.Parallel()
	m := connectclient.NewModule(
		func(c *connectclient.Config) {
			c.BaseURL = "http://dbsvc.errs.svc:8080"
		},
		connectclient.WithTLSProvider(func(context.Context) (*tls.Config, error) { return &tls.Config{MinVersion: tls.VersionTLS12}, nil }),
	)
	testza.AssertNotNil(t, m.ValidateConfig(), "a bearer token must never go out over plain HTTP")
}

func TestInit_ProductionRequiresTLS(t *testing.T) {
	t.Parallel()
	h := testkit.NewHarness(t)
	lakta.ProvideValue(h.Ctx(), config.Profile("prod"))
	m := connectclient.NewModule(func(c *connectclient.Config) { c.BaseURL = "https://dbsvc.errs.svc:8080" })
	testza.AssertNotNil(t, lakta.InitModule(h.Ctx(), m))
}

func TestAsService_TokenEndpointHangBounded(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	release := make(chan struct{})
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(tokenSrv.Close)
	t.Cleanup(func() { close(release) })

	secretFile := filepath.Join(t.TempDir(), "secret")
	testza.AssertNil(t, os.WriteFile(secretFile, []byte("s3cret"), 0o600))
	c := e.client(t,
		connectclient.WithClientCredentials(tokenSrv.URL, "tmplsvc", secretFile),
		func(c *connectclient.Config) {
			c.TokenTimeout = 200 * time.Millisecond
		},
	)

	done := make(chan error, 1)
	go func() { done <- call(connectclient.AsService(t.Context()), c) }()
	select {
	case err := <-done:
		testza.AssertNotNil(t, err)
		testza.AssertEqual(t, int32(0), e.down.calls.Load())
	case <-time.After(3 * time.Second):
		t.Fatal("AsService call still waiting on a hung token endpoint")
	}
}

func TestStream_ForwardsCredentialsAndClientIP(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")

	ctx := connectmod.WithClientIP(userCtx(t, "user-token"), netip.MustParseAddr("203.0.113.9"))
	testza.AssertNil(t, callStream(connectclient.AsUser(ctx), e.client(t)))
	testza.AssertEqual(t, "Bearer user-token", e.down.last().Get("Authorization"))
	testza.AssertEqual(t, "203.0.113.9", e.down.last().Get("X-Client-IP"))
}

func TestStream_NoCredentialModeFailsBeforeDialing(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	testza.AssertNotNil(t, callStream(t.Context(), e.client(t)))
	testza.AssertEqual(t, int32(0), e.down.calls.Load())
}

func TestStream_DownstreamErrorNotPassedThrough(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	e.down.fail = connect.CodeNotFound

	err := callStream(connectclient.WithToken(t.Context(), "t"), e.client(t))
	testza.AssertEqual(t, apperrors.CodeInternal, apperrors.FromError(err).Code)
	testza.AssertEqual(t, apperrors.CodeNotFound, apperrors.DownstreamCode(err))
}

func TestStream_DeadlineCappedAtMax(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "server")
	testza.AssertNil(t, callStream(connectclient.WithToken(t.Context(), "t"), e.client(t, func(c *connectclient.Config) { c.MaxDeadline = 2 * time.Second })))

	ms, err := strconv.Atoi(e.down.last().Get("Connect-Timeout-Ms"))
	testza.AssertNil(t, err)
	testza.AssertTrue(t, ms > 0 && ms <= 2000, ms)
}

func TestTwoInstances_ResolveByName(t *testing.T) {
	t.Parallel()

	users := connectclient.NewModule(connectclient.WithName("users"), func(c *connectclient.Config) { c.BaseURL = "http://users.test" })
	billing := connectclient.NewModule(connectclient.WithName("billing"), func(c *connectclient.Config) { c.BaseURL = "http://billing.test" })

	h := testkit.NewHarness(t)
	lakta.ProvideValue(h.Ctx(), config.Profile("test"))

	ctx, cancel := context.WithCancel(h.Ctx())
	defer cancel()

	var clients lakta.Instances[*connectclient.Client]
	probe := testkit.NewMockModule()
	probe.OnInit = func(ctx context.Context) error {
		var err error
		clients, err = lakta.Invoke[lakta.Instances[*connectclient.Client]](ctx)
		testza.AssertNil(t, err)
		cancel() // nothing blocks in Start, so this ends the run once every module is up
		return nil
	}

	testza.AssertNil(t, lakta.NewRuntime(users, billing, probe).RunContext(ctx))
	testza.AssertEqual(t, []string{"billing", "users"}, clients.Names())

	for name, m := range map[string]*connectclient.Module{"users": users, "billing": billing} {
		got, err := clients.Get(name)
		testza.AssertNil(t, err)
		testza.AssertTrue(t, got == m.Client())
	}
}
