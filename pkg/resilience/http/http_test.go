package reshttp_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	httpclient "github.com/Vilsol/lakta/pkg/http/client"
	"github.com/Vilsol/lakta/pkg/lakta"
	reshttp "github.com/Vilsol/lakta/pkg/resilience/http"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/retrypolicy"
	"github.com/failsafe-go/failsafe-go/timeout"
)

const (
	policyName = "upstream"
	payload    = "payload"
)

// upstream answers attempt n (from 1) with respond, and keeps every request body it was sent.
type upstream struct {
	*httptest.Server

	mu     sync.Mutex
	bodies []string
}

func newUpstream(t *testing.T, respond func(attempt int, w http.ResponseWriter, r *http.Request)) *upstream {
	t.Helper()

	u := &upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		u.mu.Lock()
		u.bodies = append(u.bodies, string(body))
		attempt := len(u.bodies)
		u.mu.Unlock()

		respond(attempt, w, r)
	}))
	t.Cleanup(u.Close)

	return u
}

func (u *upstream) received() []string {
	u.mu.Lock()
	defer u.mu.Unlock()

	return append([]string(nil), u.bodies...)
}

// failUntil answers 503 before the given attempt and 200 from it on.
func failUntil(ok int) func(int, http.ResponseWriter, *http.Request) {
	return func(attempt int, w http.ResponseWriter, _ *http.Request) {
		if attempt < ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "busy")

			return
		}
		_, _ = io.WriteString(w, "ok")
	}
}

func settings(client, policies map[string]any) map[string]any {
	return map[string]any{"modules": map[string]any{
		"http":       map[string]any{"client": map[string]any{config.DefaultInstanceName: client}},
		"resilience": map[string]any{"policy": map[string]any{config.DefaultInstanceName: map[string]any{"policies": policies}}},
	}}
}

func retry(attempts int) map[string]any {
	return map[string]any{policyName: map[string]any{"retry": map[string]any{"max_attempts": attempts}}}
}

// start runs a client whose resilience slot holds the named policy. The policy
// module is listed after the client: the slot's *policy.Registry parameter orders them.
func start(t *testing.T, client, policies map[string]any) *http.Client {
	t.Helper()

	s := testkit.NewSlice(t,
		httpclient.NewModule(httpclient.WithSlot(lakta.ClientSlotResilience, reshttp.NewClient(policyName))),
		policy.NewModule(),
	).WithConfig(settings(client, policies)).Start()

	return testkit.Get[*http.Client](s)
}

func do(t *testing.T, client *http.Client, method, url string, body io.Reader) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, url, body)
	testza.AssertNil(t, err)

	resp, err := client.Do(req)
	testza.AssertNil(t, err)

	defer func() { _ = resp.Body.Close() }()

	text, err := io.ReadAll(resp.Body)
	testza.AssertNil(t, err)

	return resp.StatusCode, string(text)
}

func TestNewClient_RetriesAFailedResponseThenSucceeds(t *testing.T) {
	t.Parallel()

	up := newUpstream(t, failUntil(3))
	client := start(t, nil, retry(3))

	status, body := do(t, client, http.MethodGet, up.URL, nil)
	testza.AssertEqual(t, http.StatusOK, status)
	testza.AssertEqual(t, "ok", body)
	testza.AssertEqual(t, 3, len(up.received()))
}

func TestNewClient_SendsTheBodyOnEveryAttempt(t *testing.T) {
	t.Parallel()

	up := newUpstream(t, failUntil(3))
	client := start(t, nil, retry(3))

	// net/http can rewind a strings.Reader itself.
	status, _ := do(t, client, http.MethodPut, up.URL, strings.NewReader(payload))
	testza.AssertEqual(t, http.StatusOK, status)
	testza.AssertEqual(t, []string{payload, payload, payload}, up.received())

	// It cannot rewind a plain io.Reader, which is buffered instead.
	up = newUpstream(t, failUntil(2))
	status, _ = do(t, client, http.MethodPut, up.URL, io.MultiReader(strings.NewReader("pay"), strings.NewReader("load")))
	testza.AssertEqual(t, http.StatusOK, status)
	testza.AssertEqual(t, []string{payload, payload}, up.received())
}

func TestNewClient_ReturnsTheLastResponseWhenRetriesRunOut(t *testing.T) {
	t.Parallel()

	up := newUpstream(t, failUntil(10))
	client := start(t, nil, retry(2))

	status, body := do(t, client, http.MethodGet, up.URL, nil)
	testza.AssertEqual(t, http.StatusServiceUnavailable, status)
	testza.AssertEqual(t, "busy", body)
	testza.AssertEqual(t, 2, len(up.received()))
}

func TestNewClient_LeavesOtherStatusesAlone(t *testing.T) {
	t.Parallel()

	up := newUpstream(t, func(_ int, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	client := start(t, nil, retry(3))

	status, _ := do(t, client, http.MethodGet, up.URL, nil)
	testza.AssertEqual(t, http.StatusNotFound, status)
	testza.AssertEqual(t, 1, len(up.received()))
}

func TestNewClient_EachAttemptGetsItsOwnDeadline(t *testing.T) {
	t.Parallel()

	up := newUpstream(t, func(attempt int, w http.ResponseWriter, r *http.Request) {
		if attempt == 1 {
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, "ok")
	})
	client := start(t, map[string]any{"max_deadline": "100ms"}, retry(2))

	// The first attempt uses up the whole cap; a deadline shared by the call
	// would leave the second none.
	status, body := do(t, client, http.MethodGet, up.URL, nil)
	testza.AssertEqual(t, http.StatusOK, status)
	testza.AssertEqual(t, "ok", body)
	testza.AssertEqual(t, 2, len(up.received()))
}

func TestNewClient_OpenCircuitBreakerRejectsWithoutCalling(t *testing.T) {
	t.Parallel()

	up := newUpstream(t, failUntil(10))
	client := start(t, nil, map[string]any{
		policyName: map[string]any{"circuit_breaker": map[string]any{"failure_threshold": 1, "delay": "1m"}},
	})

	status, _ := do(t, client, http.MethodGet, up.URL, nil)
	testza.AssertEqual(t, http.StatusServiceUnavailable, status)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, up.URL, nil)
	testza.AssertNil(t, err)

	_, err = client.Do(req) //nolint:bodyclose // the call is rejected
	testza.AssertTrue(t, errors.Is(err, circuitbreaker.ErrOpen))
	testza.AssertEqual(t, apperrors.CodeUnavailable, apperrors.CodeOf(err))
	testza.AssertEqual(t, 1, len(up.received()))
}

func TestNewClient_PolicyRejectionIsAnAppError(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		policy   map[string]any
		sentinel error
		code     apperrors.Code
	}{
		"rate limit": {map[string]any{"rate_limit": map[string]any{"max": 1, "period": "1m"}}, ratelimiter.ErrExceeded, apperrors.CodeResourceExhausted},
		"timed out":  {map[string]any{"timeout": "20ms"}, timeout.ErrExceeded, apperrors.CodeDeadlineExceeded},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// The first request is answered at once, the second only when its caller gives up.
			up := newUpstream(t, func(attempt int, _ http.ResponseWriter, r *http.Request) {
				if attempt > 1 {
					<-r.Context().Done()
				}
			})
			client := start(t, nil, map[string]any{policyName: tt.policy})

			status, _ := do(t, client, http.MethodGet, up.URL, nil)
			testza.AssertEqual(t, http.StatusOK, status)

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, up.URL, nil)
			testza.AssertNil(t, err)

			_, err = client.Do(req) //nolint:bodyclose // the call is rejected

			var appErr *apperrors.AppError
			testza.AssertTrue(t, errors.As(err, &appErr))
			testza.AssertEqual(t, tt.code, appErr.Code)
			testza.AssertEqual(t, tt.code, apperrors.CodeOf(err))
			testza.AssertErrorIs(t, err, tt.sentinel)
		})
	}
}

func TestNewClient_PolicyTimeoutLeavesTheBodyReadable(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	up := newUpstream(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "first ")
		_ = http.NewResponseController(w).Flush()
		<-release
		_, _ = io.WriteString(w, "second")
	})
	client := start(t, nil, map[string]any{policyName: map[string]any{"timeout": "5s"}})

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, up.URL, nil)
	testza.AssertNil(t, err)

	resp, err := client.Do(req)
	testza.AssertNil(t, err)

	// Do has returned; the rest of the body is sent only now, late enough for
	// a cancellation fired on return to have closed the connection.
	time.Sleep(50 * time.Millisecond)
	close(release)

	body, err := io.ReadAll(resp.Body)
	testza.AssertNil(t, err)
	testza.AssertNil(t, resp.Body.Close())
	testza.AssertEqual(t, "first second", string(body))
}

func TestNewClient_UnknownPolicyFailsInit(t *testing.T) {
	t.Parallel()

	err := testkit.NewSlice(t,
		httpclient.NewModule(httpclient.WithSlot(lakta.ClientSlotResilience, reshttp.NewClient("missing"))),
		policy.NewModule(),
	).WithConfig(settings(nil, retry(2))).Start().Shutdown()

	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `unknown resilience policy "missing"`)
}

func TestNewClient_WithRegistryNeedsNoPolicyModule(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	policies := policy.NewModule(policy.WithPolicy(policyName, retrypolicy.NewBuilder[any]().WithMaxAttempts(2).Build()))
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), policies))

	registry := lakta.MustInvoke[*policy.Registry](h.Ctx())

	up := newUpstream(t, failUntil(2))
	s := testkit.NewSlice(t,
		httpclient.NewModule(httpclient.WithSlot(lakta.ClientSlotResilience, reshttp.NewClient(policyName, reshttp.WithRegistry(registry)))),
	).Start()

	status, _ := do(t, testkit.Get[*http.Client](s), http.MethodGet, up.URL, nil)
	testza.AssertEqual(t, http.StatusOK, status)
	testza.AssertEqual(t, 2, len(up.received()))
}
