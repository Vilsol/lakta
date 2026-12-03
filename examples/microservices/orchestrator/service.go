package main

import (
	"context"
	"fmt"

	v1 "github.com/Vilsol/lakta/examples/microservices/gen/go/example/v1"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/samber/oops"
	"go.temporal.io/sdk/client"
)

// taskQueue must match modules.workflows.temporal.default.task_queue in lakta.yaml,
// so workflows are dispatched to the queue the Temporal worker listens on.
const taskQueue = "EXAMPLE_ORCHESTRATOR_QUEUE"

type WorkflowServer struct {
	v1.UnimplementedWorkflowServiceServer

	temporal client.Client
}

func NewServer(temporal client.Client) *WorkflowServer {
	return &WorkflowServer{temporal: temporal}
}

func (s *WorkflowServer) StartOrderWorkflow(ctx context.Context, request *v1.StartOrderWorkflowRequest) (*v1.StartOrderWorkflowResponse, error) {
	if _, err := s.temporal.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:        fmt.Sprintf("order-sequence-workflow-%s", request.GetOrderId()),
		TaskQueue: taskQueue,
	}, SingleOrderWorkflow, request.GetOrderId()); err != nil {
		return nil, oops.With("order_id", request.GetOrderId()).Wrapf(err, "failed to start order workflow")
	}

	return nil, nil
}

func (s *WorkflowServer) CompleteOrder(ctx context.Context, request *v1.CompleteOrderRequest) (*v1.CompleteOrderResponse, error) {
	return nil, apperrors.Unimplemented("method CompleteOrder not implemented")
}
