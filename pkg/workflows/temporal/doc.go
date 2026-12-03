// Package temporal provides a lakta module for Temporal workflow orchestration.
//
// Activities run through a lakta.Slots pipeline of lakta.TaskMiddleware
// (WithSlot, ReplaceSlot, WithRequiredSlots). Workflows do not: their code must
// be deterministic, so they are intercepted only by native Temporal
// interceptors (WithWorkerInterceptor, WithClientInterceptor).
//
// The pipeline's default error boundary decides retries from the code of the
// AppError (pkg/errors) an activity returns: a code the same call would get
// again (NOT_FOUND, VALIDATION, ...) becomes a non-retryable application error,
// any other code a retryable one, and both carry the code as their type. Other
// errors are left to the SDK.
package temporal
