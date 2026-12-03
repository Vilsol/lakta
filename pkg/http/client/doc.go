// Package httpclient provides a [Module] for calls to plain HTTP APIs. It
// registers a *http.Client whose transport runs the client pipeline
// ([lakta.ClientSlots]) around every request: OpenTelemetry spans and metrics,
// the X-Request-Id header and a deadline cap by default, with resilience,
// credentials and anything else added per slot:
//
//	httpclient.NewModule(
//		httpclient.WithName("billing"),
//		httpclient.WithSlot(lakta.ClientSlotResilience, reshttp.NewClient("billing")),
//		httpclient.WithSlot(lakta.ClientSlotAuth, apiKey),
//	)
//
// A slot entry is a [Middleware], the usual func(http.RoundTripper)
// http.RoundTripper, so a transport from any library fits.
//
// A response is returned whatever its status: unlike the RPC clients this one
// never turns an upstream's answer into an error. The caller reads the status
// and says what it means with an AppError. An error from Do means there was no
// response; the error mapping slot makes it an *apperrors.DownstreamError
// (UNAVAILABLE, or DEADLINE_EXCEEDED when max_deadline ran out), unless the
// caller's own context ended, in which case it is the context's error.
package httpclient
