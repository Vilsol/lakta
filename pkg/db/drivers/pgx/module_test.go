package pgx_test

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	pkgpgx "github.com/Vilsol/lakta/pkg/db/drivers/pgx"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	healthgo "github.com/hellofresh/health-go/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	primaryName = "primary"
	replicaName = "replica"
)

// requireIntegration gates container-backed integration tests behind the
// LAKTA_INTEGRATION env var so that a skipped run is explicit and never silently
// counted as "green". Set LAKTA_INTEGRATION=1 to run them.
func requireIntegration(t *testing.T) {
	t.Helper()

	if os.Getenv("LAKTA_INTEGRATION") == "" {
		t.Skip("integration test skipped: set LAKTA_INTEGRATION=1 to run")
	}
}

func startPostgresContainer(t *testing.T) string {
	t.Helper()

	requireIntegration(t)

	ctx := context.Background()

	ctr, err := tcpostgres.Run(ctx, "postgres:17-alpine",
		tcpostgres.WithDatabase("test"),
		tcpostgres.WithUsername("test"),
		tcpostgres.WithPassword("test"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		t.Skipf("postgres container unavailable: %v", err)
	}

	t.Cleanup(func() { _ = ctr.Terminate(context.Background()) })

	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	testza.AssertNil(t, err)

	return dsn
}

func TestPGXModule_ConfigPath(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "modules.db.pgx.default", pkgpgx.NewModule().ConfigPath())
}

func TestPGXModule_Name(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "default", pkgpgx.NewModule().Name())
	testza.AssertEqual(t, "custom", pkgpgx.NewModule(pkgpgx.WithName("custom")).Name())
}

func TestPGXModule_StartAsync_RegistersPool(t *testing.T) {
	t.Parallel()

	dsn := startPostgresContainer(t)
	h := testkit.NewHarness(t)
	m := pkgpgx.NewModule(func(c *pkgpgx.Config) { c.DSN = dsn })

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	testza.AssertNil(t, m.StartAsync(h.Ctx()))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	pool, err := lakta.Invoke[*pgxpool.Pool](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, pool)
}

func TestPGXModule_StartAsync_RegistersSQLDB(t *testing.T) {
	t.Parallel()

	dsn := startPostgresContainer(t)
	h := testkit.NewHarness(t)
	m := pkgpgx.NewModule(func(c *pkgpgx.Config) { c.DSN = dsn })

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	testza.AssertNil(t, m.StartAsync(h.Ctx()))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	db, err := lakta.Invoke[*sql.DB](h.Ctx())
	testza.AssertNil(t, err)
	testza.AssertNotNil(t, db)
}

func TestPGXModule_StartAsync_RegistersHealthCheck(t *testing.T) {
	t.Parallel()

	dsn := startPostgresContainer(t)
	h := testkit.NewHarness(t)

	healthInstance, err := healthgo.New()
	testza.AssertNil(t, err)
	testkit.WithValue(h, healthInstance)

	m := pkgpgx.NewModule(func(c *pkgpgx.Config) {
		c.DSN = dsn
		c.HealthCheck = true
	})

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	testza.AssertNil(t, m.StartAsync(h.Ctx()))

	// Verify postgres check passes while pool is open.
	result := healthInstance.Measure(context.Background())
	testza.AssertEqual(t, healthgo.StatusOK, result.Status)
	testza.AssertEqual(t, 0, len(result.Failures))

	// Shut down the pool and confirm the postgres check now fails.
	testza.AssertNil(t, m.Shutdown(context.Background()))

	result = healthInstance.Measure(context.Background())
	testza.AssertNotEqual(t, healthgo.StatusOK, result.Status)
	testza.AssertTrue(t, len(result.Failures["postgres-default"]) > 0)
}

func TestPGXModule_Shutdown_ClosesPool(t *testing.T) {
	t.Parallel()

	dsn := startPostgresContainer(t)
	h := testkit.NewHarness(t)
	m := pkgpgx.NewModule(func(c *pkgpgx.Config) { c.DSN = dsn })

	testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
	testza.AssertNil(t, m.StartAsync(h.Ctx()))

	pool, err := lakta.Invoke[*pgxpool.Pool](h.Ctx())
	testza.AssertNil(t, err)

	if pool == nil {
		t.FailNow()
	}

	testza.AssertNil(t, m.Shutdown(context.Background()))

	pingCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	testza.AssertNotNil(t, pool.Ping(pingCtx))
}

// unreachableDSN points at a port nothing listens on. Creating a pool does not
// dial, so tests that stop after Init need no database.
func unreachableDSN(database string) string {
	return "postgres://u:p@127.0.0.1:1/" + database
}

// initPools inits one module per instance name into a shared harness context.
func initPools(t *testing.T, names ...string) context.Context {
	t.Helper()

	h := testkit.NewHarness(t)
	for _, name := range names {
		m := pkgpgx.NewModule(pkgpgx.WithName(name), func(c *pkgpgx.Config) { c.DSN = unreachableDSN(name) })
		testza.AssertNil(t, lakta.InitModule(h.Ctx(), m))
		t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	}

	return h.Ctx()
}

func TestPGXModule_TwoInstancesInOneRuntime(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var (
		pools lakta.Instances[*pgxpool.Pool]
		dbs   lakta.Instances[*sql.DB]
	)

	probe := lakta.Provide(func(p lakta.Instances[*pgxpool.Pool], d lakta.Instances[*sql.DB]) *struct{} {
		pools, dbs = p, d
		cancel()
		return &struct{}{}
	})

	// StartAsync has no database to reach, so the run ends in an error once
	// Init is done; only what Init registered is under test.
	_ = lakta.NewRuntime(
		pkgpgx.NewModule(pkgpgx.WithName(primaryName), func(c *pkgpgx.Config) { c.DSN = unreachableDSN(primaryName) }),
		pkgpgx.NewModule(pkgpgx.WithName(replicaName), func(c *pkgpgx.Config) { c.DSN = unreachableDSN(replicaName) }),
		probe,
	).RunContext(ctx)

	testza.AssertEqual(t, []string{primaryName, replicaName}, pools.Names())
	testza.AssertEqual(t, []string{primaryName, replicaName}, dbs.Names())

	for _, name := range pools.Names() {
		pool, err := pools.Get(name)
		testza.AssertNil(t, err)
		testza.AssertEqual(t, name, pool.Config().ConnConfig.Database)
	}

	primary, err := dbs.Get(primaryName)
	testza.AssertNil(t, err)
	replica, err := dbs.Get(replicaName)
	testza.AssertNil(t, err)
	testza.AssertFalse(t, primary == replica)
}

func TestPGXModule_Init_HealthCheckWithoutHealthModuleFails(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	m := pkgpgx.NewModule(func(c *pkgpgx.Config) {
		c.DSN = unreachableDSN("db")
		c.HealthCheck = true
	})

	err := lakta.InitModule(h.Ctx(), m)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "health module")
}

func TestQNamed_ResolvesThePoolOfThatName(t *testing.T) {
	t.Parallel()

	ctx := initPools(t, primaryName, replicaName)

	pools, err := lakta.Invoke[lakta.Instances[*pgxpool.Pool]](ctx)
	testza.AssertNil(t, err)

	for _, name := range []string{primaryName, replicaName} {
		pool, getErr := pools.Get(name)
		testza.AssertNil(t, getErr)
		testza.AssertTrue(t, pkgpgx.QNamed(ctx, name) == pkgpgx.Querier(pool))
	}

	_, err = pkgpgx.QNamed(ctx, "missing").Exec(ctx, "SELECT 1")
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `no instance "missing"`)
}

func TestQ_ResolvesTheOnlyOrDefaultPool(t *testing.T) {
	t.Parallel()

	only := initPools(t, "main")
	pool, err := lakta.Invoke[*pgxpool.Pool](only)
	testza.AssertNil(t, err)
	testza.AssertTrue(t, pkgpgx.Q(only) == pkgpgx.Querier(pool))

	withDefault := initPools(t, replicaName, "default")
	pool, err = lakta.Invoke[*pgxpool.Pool](withDefault)
	testza.AssertNil(t, err)
	testza.AssertEqual(t, "default", pool.Config().ConnConfig.Database)
	testza.AssertTrue(t, pkgpgx.Q(withDefault) == pkgpgx.Querier(pool))

	// Neither is the default, so an unnamed helper must not guess.
	ambiguous := initPools(t, primaryName, replicaName)
	_, err = pkgpgx.Q(ambiguous).Exec(ambiguous, "SELECT 1")
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `none is named "default"`)

	called := false
	err = pkgpgx.WithTx(ambiguous, func(context.Context) error {
		called = true
		return nil
	})
	testza.AssertNotNil(t, err)
	testza.AssertFalse(t, called)
}
