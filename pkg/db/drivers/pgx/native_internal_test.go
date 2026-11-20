package pgx

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	nativeConnConfig    = "conn_config"
	nativeRuntimeParams = "runtime_params"
)

func TestNative_ReachesPoolConfig(t *testing.T) {
	t.Parallel()

	m := NewModule()
	testza.AssertNil(t, m.LoadConfig(pgxKoanf(t, map[string]any{
		"dsn": testDSN + "?application_name=svc",
		config.NativeKey: map[string]any{
			"min_idle_conns":           2,
			"max_conn_lifetime_jitter": "30s",
			nativeConnConfig: map[string]any{
				"connect_timeout":          "3s",
				"statement_cache_capacity": 64,
				nativeRuntimeParams:        map[string]any{"search_path": "app", "statement_timeout": "1"},
			},
		},
	})))

	pool, err := m.config.NewPoolConfig()
	testza.AssertNil(t, err)

	testza.AssertEqual(t, int32(2), pool.MinIdleConns)
	testza.AssertEqual(t, 30*time.Second, pool.MaxConnLifetimeJitter)
	testza.AssertEqual(t, 3*time.Second, pool.ConnConfig.ConnectTimeout)
	testza.AssertEqual(t, 64, pool.ConnConfig.StatementCacheCapacity)

	// Lowest first: what pgx parsed from the DSN, the native block, the module's own keys.
	testza.AssertEqual(t, "svc", pool.ConnConfig.RuntimeParams["application_name"])
	testza.AssertEqual(t, "app", pool.ConnConfig.RuntimeParams["search_path"])
	testza.AssertEqual(t, "30000", pool.ConnConfig.RuntimeParams["statement_timeout"])
	testza.AssertEqual(t, NewDefaultConfig().MaxOpenConns, pool.MaxConns)
	testza.AssertEqual(t, "localhost", pool.ConnConfig.Host)

	// The value is still the one pgx's own parser produced: pgxpool refuses any other.
	built, err := pgxpool.NewWithConfig(t.Context(), pool)
	testza.AssertNil(t, err)
	built.Close()
}

func TestNative_ReservedFieldsExistInPoolConfig(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, config.CheckNative(NewDefaultConfig()))
}

func TestNative_IsStrict(t *testing.T) {
	t.Parallel()

	native := func(values map[string]any) error {
		return NewModule().LoadConfig(pgxKoanf(t, map[string]any{config.NativeKey: values}))
	}

	err := native(map[string]any{"min_idle_cons": 2})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `key modules.db.pgx.default.native.min_idle_cons (did you mean "min_idle_conns"?)`)

	// Functions are not keys.
	testza.AssertNotNil(t, native(map[string]any{"before_connect": "x"}))
	testza.AssertNotNil(t, native(map[string]any{nativeConnConfig: map[string]any{"dial_func": "x"}}))

	err = native(map[string]any{"max_conns": 3})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "use modules.db.pgx.default.max_open_conns")

	err = native(map[string]any{nativeConnConfig: map[string]any{"password": "x"}})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "use modules.db.pgx.default.dsn")

	err = native(map[string]any{nativeConnConfig: map[string]any{nativeRuntimeParams: "x"}})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "key modules.db.pgx.default.native.conn_config.runtime_params must be of type map[string]string")
}
