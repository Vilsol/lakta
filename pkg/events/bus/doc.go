// Package bus provides an in-process typed event bus for communication between modules.
// Every async delivery goes through a lakta.Slots pipeline of
// lakta.TaskMiddleware (request ID, failure log, panic recovery, deadline)
// that WithSlot, ReplaceSlot and WithRequiredSlots change.
package bus
