package fiberserver_test

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/health"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/gofiber/fiber/v3"
)

const (
	// Long enough for the few requests the test makes while the service drains.
	drainDelay  = 500 * time.Millisecond
	drainBounds = 5 * time.Second
)

type httpAnswer struct {
	status int
	body   string
	err    error
}

func httpGet(url string) httpAnswer {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return httpAnswer{err: err}
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return httpAnswer{err: err}
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)

	return httpAnswer{status: resp.StatusCode, body: string(body), err: err}
}

// A request in flight when the shutdown signal arrives must finish: neither
// the signal nor the listener closing may cancel its context. Meanwhile the
// health route answers not ready and the server keeps serving for the delay.
func TestFiberModule_DrainFinishesInFlightRequests(t *testing.T) {
	t.Parallel()

	reached := make(chan struct{}, 1)
	release := make(chan struct{})

	m := fiberserver.NewModule(
		func(c *fiberserver.Config) {
			c.Host = loopbackHost
			c.Port = 0
			c.HealthPath = healthPath
		},
		fiberserver.WithRouter(func(app *fiber.App) {
			app.Get("/slow", func(c fiber.Ctx) error {
				reached <- struct{}{}

				select {
				case <-c.Context().Done():
					return c.Context().Err() // the failure this test is about
				case <-release:
					return c.SendString("done")
				}
			})
			app.Get("/fast", func(c fiber.Ctx) error { return c.SendString("ok") })
		}),
	)

	h := testkit.NewRuntimeHarness(t, testkit.WithDrainDelay(drainDelay), health.NewModule(), m)
	addr := testkit.WaitForAddr(t, m)
	base := "http://" + addr.String()

	testza.AssertEqual(t, http.StatusOK, httpGet(base+healthPath).status)

	inflight := make(chan httpAnswer, 1)
	go func() { inflight <- httpGet(base + "/slow") }()

	select {
	case <-reached:
	case <-time.After(drainBounds):
		t.Fatal("request did not reach handler")
	}

	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- h.Shutdown() }()

	var notReady httpAnswer
	for deadline := time.Now().Add(drainBounds); notReady.status != http.StatusServiceUnavailable; {
		if time.Now().After(deadline) {
			t.Fatalf("health route never reported not ready, last answer: %+v", notReady)
		}
		notReady = httpGet(base + healthPath)
	}
	testza.AssertContains(t, notReady.body, health.LifecycleCheck)
	testza.AssertContains(t, notReady.body, "draining")

	// Not ready, but still serving: a load balancer needs time to notice.
	fast := httpGet(base + "/fast")
	testza.AssertNil(t, fast.err)
	testza.AssertEqual(t, http.StatusOK, fast.status)

	testkit.WaitForClosed(t, addr)

	close(release)

	got := <-inflight
	testza.AssertNil(t, got.err)
	testza.AssertEqual(t, http.StatusOK, got.status)
	testza.AssertEqual(t, "done", got.body)

	select {
	case err := <-shutdownDone:
		testza.AssertNil(t, err)
	case <-time.After(drainBounds):
		t.Fatal("shutdown did not complete")
	}
}
