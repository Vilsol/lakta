package grpcclient

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	"go.opentelemetry.io/otel/attribute"
)

func TestTargetAttributes_NameTheCalleeAsConfigured(t *testing.T) {
	t.Parallel()

	address := func(host string) attribute.KeyValue { return attribute.String(attrServerAddress, host) }
	port := func(number int) attribute.KeyValue { return attribute.Int(attrServerPort, number) }

	tests := map[string][]attribute.KeyValue{
		"billing.internal:50051":                 {address("billing.internal"), port(50051)},
		"billing.internal":                       {address("billing.internal")},
		"dns:///billing.internal:50051":          {address("billing.internal"), port(50051)},
		"dns://10.0.0.53/billing.internal:50051": {address("billing.internal"), port(50051)},
		"[::1]:50051":                            {address("::1"), port(50051)},
		"passthrough:///bufnet":                  {address("bufnet")},
		"":                                       nil,
	}

	for target, want := range tests {
		testza.AssertEqual(t, want, targetAttributes(target), target)
	}
}
