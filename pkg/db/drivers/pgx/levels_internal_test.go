package pgx

// Shared log-level name literals for table tests; declared once to satisfy
// goconst across the internal test files.
const (
	lvlTrace   = "trace"
	lvlDebug   = "debug"
	lvlInfo    = "info"
	lvlWarn    = "warn"
	lvlWarning = "warning"
	lvlError   = "error"
	lvlNone    = "none"
)

const testDSN = "postgres://u:p@localhost:5432/db" //nolint:gosec // test DSN, not a real credential
