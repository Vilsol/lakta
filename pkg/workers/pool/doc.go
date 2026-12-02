// Package pool provides lifecycle-managed worker pools with bounded queues
// for background task execution. Every task goes through a lakta.Slots
// pipeline of lakta.TaskMiddleware (request ID, failure log, panic recovery,
// deadline) that WithSlot, ReplaceSlot and WithRequiredSlots change.
package pool
