package pgx_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/MarvinJWendt/testza"
	pkgpgx "github.com/Vilsol/lakta/pkg/db/drivers/pgx"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
)

// TestPGXModule_Init_Error_DoesNotLeakPassword guards Init's error path: the
// DSN embeds the password, and the runtime logs Init errors, so the error must
// never carry the raw DSN. A DSN with an unparsable port fails Init
// synchronously without needing a database.
func TestPGXModule_Init_Error_DoesNotLeakPassword(t *testing.T) {
	t.Parallel()

	const password = "sup3rs3cretPW"

	dsn := "postgres://dbuser:" + password + "@localhost:notaport/appdb"
	m := pkgpgx.NewModule(func(c *pkgpgx.Config) { c.DSN = dsn })
	h := testkit.NewHarness(t)

	err := lakta.InitModule(h.Ctx(), m)
	testza.AssertNotNil(t, err)

	// Neither the message nor the structured (logged) form may contain the password.
	verbose := fmt.Sprintf("%+v", err)
	testza.AssertFalse(t, strings.Contains(err.Error(), password))
	testza.AssertFalse(t, strings.Contains(verbose, password))

	// Non-sensitive connection context should still be attached for debugging.
	testza.AssertTrue(t, strings.Contains(verbose, "appdb"))
}
