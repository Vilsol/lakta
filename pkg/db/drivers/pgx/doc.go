// Package pgx provides a lakta module for PostgreSQL connections using pgx.
//
// The pool is bounded out of the box: connection lifetime, idle time,
// health-check period and a Postgres statement_timeout all have defaults (see
// NewDefaultConfig). Raise statement_timeout, or disable it with 0, for long
// migrations or reports.
package pgx
