package main

import (
	"context"
	"log/slog"
	"time"

	v1 "github.com/Vilsol/lakta/examples/microservices/gen/go/example/v1"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/slox"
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
	// Carries the request_id of the HTTP request that placed the order.
	slox.Info(ctx, "updating order status", slog.String("order_id", orderID), slog.String("status", orderStatus.String()))

	_, err := a.data.UpdateOrderStatus(ctx, &v1.UpdateOrderStatusRequest{
		OrderId:   orderID,
		NewStatus: orderStatus,
	})
	if err != nil {
		// No retry makes a missing order appear: a NOT_FOUND of our own fails the
		// activity for good, where the bare downstream failure would be retried.
		if apperrors.DownstreamCode(err) == apperrors.CodeNotFound {
			return apperrors.NotFound("order not found").WithCause(err)
		}

		return oops.With("order_id", orderID).Wrapf(err, "failed to update order status")
	}

	return nil
}
