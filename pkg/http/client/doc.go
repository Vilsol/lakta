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
package httpclient
