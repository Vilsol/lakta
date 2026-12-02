package temporal

import (
	"context"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/workflow"
)

const requestIDHeader = "lakta-request-id"

type requestIDKey struct{}

// requestIDPropagator carries the lakta request ID of the call that starts a
// workflow into the workflow and on into its activities and child workflows,
// so their log lines join that request's.
type requestIDPropagator struct{}

func (requestIDPropagator) Inject(ctx context.Context, writer workflow.HeaderWriter) error {
	return writeRequestID(lakta.RequestID(ctx), writer)
}

func (requestIDPropagator) Extract(ctx context.Context, reader workflow.HeaderReader) (context.Context, error) {
	if id := readRequestID(reader); id != "" {
		ctx = lakta.WithRequestID(ctx, id)
	}

	return ctx, nil
}

func (requestIDPropagator) InjectFromWorkflow(ctx workflow.Context, writer workflow.HeaderWriter) error {
	id, _ := ctx.Value(requestIDKey{}).(string)

	return writeRequestID(id, writer)
}

//nolint:ireturn // the workflow.ContextPropagator signature
func (requestIDPropagator) ExtractToWorkflow(ctx workflow.Context, reader workflow.HeaderReader) (workflow.Context, error) {
	if id := readRequestID(reader); id != "" {
		ctx = workflow.WithValue(ctx, requestIDKey{}, id)
	}

	return ctx, nil
}

func writeRequestID(id string, writer workflow.HeaderWriter) error {
	if id == "" {
		return nil
	}

	payload, err := converter.GetDefaultDataConverter().ToPayload(id)
	if err != nil {
		return oops.Wrapf(err, "failed to encode request ID header")
	}
	writer.Set(requestIDHeader, payload)

	return nil
}

// readRequestID treats a header it cannot decode as absent: a request ID is
// not worth failing a workflow or an activity over.
func readRequestID(reader workflow.HeaderReader) string {
	payload, ok := reader.Get(requestIDHeader)
	if !ok {
		return ""
	}

	var id string
	if err := converter.GetDefaultDataConverter().FromPayload(payload, &id); err != nil {
		return ""
	}

	return id
}
