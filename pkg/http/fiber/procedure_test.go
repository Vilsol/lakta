package fiberserver_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MarvinJWendt/testza"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/gofiber/fiber/v3"
)

// Authorization lets a request without a procedure through to the router, so
// a path fiber serves must never go unnamed or be named by another route.
func TestProcedure_AgreesWithTheRouter(t *testing.T) {
	t.Parallel()

	patterns := []string{
		"/", "/int/:id<int>", "/re/:id<regex(^[a-z]+$)>", "/opt/:id?", "/esc/name\\:verb", "/Case/Path/", "/g/x", "/g/:id", "/files/*",
		"/plus/+", "/a/:b/c/:d?", "/a-:b", "/flights/:from-:to", "/x/", "/UPPER/:Id/", "/api/v1/:name.:ext", "/sp ace/:id",
	}
	paths := []string{
		"/", "//", "/int/12", "/int/12/", "/int/zz", "/re/abc", "/RE/abc/", "/re/123", "/opt", "/opt/", "/opt//", "/opt/1", "/OPT/1/",
		"/esc/name:verb", "/esc/name:verb/", "/case/path", "/CASE/PATH/", "/Case/Path", "/g/x", "/g/x/", "/G/X//", "/g/y", "/files", "/files/",
		"/files/a/b", "/FILES/a/", "/plus", "/plus/", "/plus/a", "/a/1/c", "/a/1/c/", "/a/1/c/2", "/A/1/C/2/", "/a-1", "/flights/a-b", "/x", "/x/",
		"/upper/1", "/UPPER/1/", "/upper/1//", "/api/v1/f.txt", "/API/V1/f.TXT/", "/sp%20ace/1", "/g/x/y", "/nowhere", "/a/1/c/2/3",
	}

	for _, config := range []fiber.Config{
		{}, {StrictRouting: true}, {CaseSensitive: true}, {StrictRouting: true, CaseSensitive: true}, {UnescapePath: true},
	} {
		var (
			named string
			ok    bool
		)

		app := fiber.New(config)
		app.Use(func(c fiber.Ctx) error {
			named, ok = fiberserver.Procedure(c)
			return c.Next()
		})
		for _, pattern := range patterns {
			app.Get(pattern, func(c fiber.Ctx) error { return c.SendString(c.Method() + " " + c.Route().Path) })
		}

		served := 0
		for _, path := range paths {
			named, ok = "", false

			resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://localhost"+path, nil))
			testza.AssertNoError(t, err)
			body, err := io.ReadAll(resp.Body)
			testza.AssertNoError(t, err)
			testza.AssertNoError(t, resp.Body.Close())

			if resp.StatusCode == http.StatusOK {
				served++
				testza.AssertEqual(t, string(body), named, path)
			} else {
				testza.AssertFalse(t, ok, "%s is named %s but answered %d", path, named, resp.StatusCode)
			}
		}
		testza.AssertGreater(t, served, len(paths)/3)
	}
}
