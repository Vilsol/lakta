package fiberserver_test

import (
	"net"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/testkit"
)

// A load balancer opens connections ahead of need. One that never carried a
// request must not hold the shutdown until the read timeout runs out.
func TestShutdown_DoesNotWaitForAConnectionThatNeverSentARequest(t *testing.T) {
	t.Parallel()

	m := fiberserver.NewModule(func(c *fiberserver.Config) {
		c.Host = loopbackHost
		c.Port = 0
		c.ReadTimeout = time.Minute
	})
	rh := testkit.NewRuntimeHarness(t, m)

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", testkit.WaitForAddr(t, m).String())
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	// Long enough for the server to have accepted it and for it to count as unused.
	time.Sleep(600 * time.Millisecond)

	start := time.Now()
	testza.AssertNil(t, rh.Shutdown())
	testza.AssertTrue(t, time.Since(start) < 5*time.Second, "shutdown took %s", time.Since(start))

	// The server closed it: the client reads end of stream, not a timeout.
	testza.AssertNil(t, conn.SetReadDeadline(time.Now().Add(time.Second)))
	_, err = conn.Read(make([]byte, 1))
	testza.AssertNotNil(t, err)

	netErr, isNet := err.(net.Error) //nolint:errorlint // the raw read error is what is inspected
	testza.AssertFalse(t, isNet && netErr.Timeout(), "the connection was left open: %v", err)
}
