// Package temporal provides a lakta module for Temporal workflow orchestration.
//
// Activities run through a lakta.Slots pipeline of lakta.TaskMiddleware
// (WithSlot, ReplaceSlot, WithRequiredSlots). Workflows do not: their code must
// be deterministic, so they are intercepted only by native Temporal
// interceptors (WithWorkerInterceptor, WithClientInterceptor).
package temporal
