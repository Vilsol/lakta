package main

import (
	"context"
	"time"

	v1 "github.com/Vilsol/lakta/examples/microservices/gen/go/example/v1"
	"github.com/samber/oops"
	"go.temporal.io/sdk/workflow"
)

// Activities holds what the activities need, injected once at startup.
type Activities struct {
	data v1.DataServiceClient
}

func NewActivities(data v1.DataServiceClient) *Activities {
	return &Activities{data: data}
}

func SingleOrderWorkflow(ctx workflow.Context, orderID string) error {
	// Only names the activity methods for Temporal; the worker runs the
	// registered instance.
	var a *Activities

	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: time.Minute,
	})

	// Transition to "CONFIRMED"
	if err := workflow.ExecuteActivity(ctx, a.UpdateOrderStatus, orderID, v1.OrderStatus_ORDER_STATUS_CONFIRMED).Get(ctx, nil); err != nil {
		return err
	}

	// Transition to "PREPARING"
	if err := workflow.ExecuteActivity(ctx, a.UpdateOrderStatus, orderID, v1.OrderStatus_ORDER_STATUS_PREPARING).Get(ctx, nil); err != nil {
		return err
	}

	// Transition to "READY"
	if err := workflow.ExecuteActivity(ctx, a.UpdateOrderStatus, orderID, v1.OrderStatus_ORDER_STATUS_READY).Get(ctx, nil); err != nil {
		return err
	}

	return nil
}

func (a *Activities) UpdateOrderStatus(ctx context.Context, orderID string, orderStatus v1.OrderStatus) error {
	_, err := a.data.UpdateOrderStatus(ctx, &v1.UpdateOrderStatusRequest{
		OrderId:   orderID,
		NewStatus: orderStatus,
	})
	if err != nil {
		return oops.Wrapf(err, "failed to update order status")
	}

	return nil
}
