package management_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/http/management"
	"github.com/Vilsol/lakta/pkg/testkit"
)

// Without a health registry nothing else would say so: /ready itself answers
// not ready once the service drains. /health is liveness and does not change,
// and the server answers both for the whole drain delay.
func TestReady_NotReadyWhileDrainingWithoutAHealthRegistry(t *testing.T) {
	t.Parallel()

	const (
		// Long enough for the few requests the test makes while the service drains.
		drainDelay = 500 * time.Millisecond
		bounds     = 5 * time.Second
	)

	m := management.NewModule(func(c *management.Config) {
		c.Host = "127.0.0.1"
		c.Port = 0
	})
	h := testkit.NewRuntimeHarness(t, testkit.WithDrainDelay(drainDelay), m)
	base := "http://" + testkit.WaitForAddr(t, m).String()

	code, body := get(t, base+"/ready")
	testza.AssertEqual(t, http.StatusOK, code)
	testza.AssertEqual(t, `{"status":"OK"}`, body)

	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- h.Shutdown() }()

	for deadline := time.Now().Add(bounds); code != http.StatusServiceUnavailable; {
		if time.Now().After(deadline) {
			t.Fatal("/ready never reported not ready")
		}

		code, body = get(t, base+"/ready")
	}

	testza.AssertContains(t, body, `"lifecycle"`)
	testza.AssertContains(t, body, "draining")

	code, body = get(t, base+"/health")
	testza.AssertEqual(t, http.StatusOK, code)
	testza.AssertEqual(t, `{"status":"OK"}`, body)

	testza.AssertNil(t, <-shutdownDone)
}
