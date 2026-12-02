// Package scheduler provides a config-driven cron/interval job scheduler as a
// lakta AsyncModule, wrapping go-co-op/gocron v2 with code-owned handlers,
// overlap policies, per-job timezone/jitter and hot-reload. Every run goes
// through a lakta.Slots pipeline of lakta.TaskMiddleware (span, request ID,
// log line, failure log, panic recovery, deadline) that WithSlot, ReplaceSlot
// and WithRequiredSlots change.
package scheduler
