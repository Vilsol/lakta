package sql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Masterminds/squirrel"
	pkgsql "github.com/Vilsol/lakta/pkg/db/sql"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestSQLModule_Init_RegistersProvider(t *testing.T) {
	t.Parallel()

	if os.Getenv("LAKTA_INTEGRATION") == "" {
		t.Skip("integration test skipped: set LAKTA_INTEGRATION=1 to run")
	}

	db, err := sql.Open("pgx", "postgres://test:test@localhost:5432/test")
	testza.AssertNil(t, err)
	t.Cleanup(func() { _ = db.Close() })

	if pingErr := db.PingContext(context.Background()); pingErr != nil {
		t.Skipf("postgres unavailable: %v", pingErr)
	}

	h := testkit.NewHarness(t)
	testkit.WithValue(h, db)

	m := pkgsql.NewModule()
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))

	builder, invokeErr := lakta.Invoke[*squirrel.StatementBuilderType](h.Ctx())
	testza.AssertNil(t, invokeErr)
	testza.AssertNotNil(t, builder)
}

func TestSQLModule_Shutdown_IsNoOp(t *testing.T) {
	t.Parallel()

	m := pkgsql.NewModule()
	testza.AssertNil(t, m.Shutdown(context.Background()))
}

// recordingConnector backs a *sql.DB that needs no database: it records the
// statements prepared on it, which tells the instances apart.
type recordingConnector struct {
	prepared *[]string
}

func (c recordingConnector) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c recordingConnector) Driver() driver.Driver                        { return nil }
func (c recordingConnector) Close() error                                 { return nil }
func (c recordingConnector) Begin() (driver.Tx, error)                    { return nil, driver.ErrSkip }

func (c recordingConnector) Prepare(query string) (driver.Stmt, error) {
	*c.prepared = append(*c.prepared, query)
	return nil, errors.New("recorded")
}

type dbModule struct {
	lakta.NamedBase

	db *sql.DB
}

func newDBModule(name string, prepared *[]string) *dbModule {
	return &dbModule{NamedBase: lakta.NewNamedBase(name), db: sql.OpenDB(recordingConnector{prepared: prepared})}
}

func (m *dbModule) Init() *sql.DB                  { return m.db }
func (m *dbModule) Shutdown(context.Context) error { return m.db.Close() } //nolint:wrapcheck // test double

// runBuilders runs the modules until Init is done and returns every builder they registered.
func runBuilders(t *testing.T, modules ...lakta.Module) lakta.Instances[*squirrel.StatementBuilderType] {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var builders lakta.Instances[*squirrel.StatementBuilderType]

	probe := lakta.Provide(func(instances lakta.Instances[*squirrel.StatementBuilderType]) *struct{} {
		builders = instances

		// Used here because the databases close when the runtime stops.
		for _, name := range instances.Names() {
			builder, err := instances.Get(name)
			testza.AssertNil(t, err)
			_, err = builder.Select("1").From(name).ExecContext(ctx)
			testza.AssertNotNil(t, err)
		}

		cancel()

		return &struct{}{}
	})

	testza.AssertNil(t, lakta.NewRuntime(append(modules, probe)...).RunContext(ctx))

	return builders
}

func TestSQLModule_NamedInstancesUseTheDBOfTheSameName(t *testing.T) {
	t.Parallel()

	var primary, replica []string

	// Listed builder-first: order comes from the dependencies.
	builders := runBuilders(t,
		pkgsql.NewModule(pkgsql.WithName("replica")),
		pkgsql.NewModule(pkgsql.WithName("primary")),
		newDBModule("primary", &primary),
		newDBModule("replica", &replica),
	)

	testza.AssertEqual(t, []string{"primary", "replica"}, builders.Names())
	testza.AssertEqual(t, []string{"SELECT 1 FROM primary"}, primary)
	testza.AssertEqual(t, []string{"SELECT 1 FROM replica"}, replica)
}

func TestSQLModule_UnnamedTakesTheOnlyDB(t *testing.T) {
	t.Parallel()

	var primary []string

	builders := runBuilders(t, pkgsql.NewModule(), newDBModule("primary", &primary))

	testza.AssertEqual(t, []string{lakta.DefaultInstance}, builders.Names())
	testza.AssertEqual(t, []string{"SELECT 1 FROM default"}, primary)
}

func TestSQLModule_UnnamedTakesTheDefaultDB(t *testing.T) {
	t.Parallel()

	var def, replica []string

	runBuilders(t, pkgsql.NewModule(), newDBModule(lakta.DefaultInstance, &def), newDBModule("replica", &replica))

	testza.AssertEqual(t, []string{"SELECT 1 FROM default"}, def)
	testza.AssertEqual(t, 0, len(replica))
}

func TestSQLModule_NamedWithoutMatchingDBFails(t *testing.T) {
	t.Parallel()

	var primary []string

	err := lakta.NewRuntime(pkgsql.NewModule(pkgsql.WithName("replica")), newDBModule("primary", &primary)).RunContext(t.Context())
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `no instance "replica"`)
}

func TestSQLModule_RequiresADB(t *testing.T) {
	t.Parallel()

	testza.AssertErrorIs(t, lakta.NewRuntime(pkgsql.NewModule()).Validate(), lakta.ErrUnmetDependency)
}
