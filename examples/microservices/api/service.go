package main

import (
	"fmt"
	"time"

	v1 "github.com/Vilsol/lakta/examples/microservices/gen/go/example/v1"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/samber/oops"
)

const (
	deliveryFeeCents = 500
	taxPercent       = 0.1 // 10%

	maxSimulatedWork = 10 * time.Second
)

type handlers struct {
	data     v1.DataServiceClient
	workflow v1.WorkflowServiceClient
}

func newHandlers(data v1.DataServiceClient, workflow v1.WorkflowServiceClient) *handlers {
	return &handlers{data: data, workflow: workflow}
}

func registerRoutes(app *fiber.App, h *handlers) {
	app.Get("/restaurants", h.getRestaurants)
	app.Get("/restaurants/:id", h.getRestaurant)
	app.Get("/restaurants/:id/menu", h.getRestaurantMenu)

	app.Post("/orders", h.postOrder)
	app.Get("/orders/:id", h.getOrder)
	app.Get("/customers/:id/orders", h.getCustomerOrders)
}

// uuidParam reads a path parameter the data service uses as a UUID key. Checked
// here because a malformed one fails in Postgres, which this service's caller
// would be told as an internal error.
func uuidParam(c fiber.Ctx, name string) (string, error) {
	id, err := uuid.Parse(c.Params(name))
	if err != nil {
		return "", apperrors.Validation("malformed path parameter").WithField(name, "uuid").WithCause(err)
	}

	return id.String(), nil
}

// simulateWork holds the request for the duration in its "delay" query
// parameter, standing in for slow work. It is how the example (and its
// end-to-end test) shows that a request in flight when the service is told to
// stop still gets its answer: the wait ends early only if the request's own
// context does.
func simulateWork(c fiber.Ctx) error {
	raw := c.Query("delay")
	if raw == "" {
		return nil
	}

	delay, err := time.ParseDuration(raw)
	if err != nil {
		return apperrors.Validation("malformed query parameter").WithField("delay", "duration").WithCause(err)
	}

	if delay < 0 || delay > maxSimulatedWork {
		return apperrors.Validation("malformed query parameter").WithField("delay", "between 0 and "+maxSimulatedWork.String())
	}

	select {
	case <-time.After(delay):
		return nil
	case <-c.Context().Done():
		return oops.Wrapf(c.Context().Err(), "request ended during simulated work")
	}
}

func (h *handlers) getRestaurants(c fiber.Ctx) error {
	if err := simulateWork(c); err != nil {
		return err
	}

	resp, err := h.data.ListRestaurants(c.Context(), &v1.ListRestaurantsRequest{
		Limit:  uint64(fiber.Query[int](c, "limit", 20)),
		Offset: uint64(fiber.Query[int](c, "offset", 0)),
	})
	if err != nil {
		return oops.Wrapf(err, "failed to list restaurants")
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"restaurants": resp.GetRestaurants(),
	})
}

func (h *handlers) getRestaurant(c fiber.Ctx) error {
	id, err := uuidParam(c, "id")
	if err != nil {
		return err
	}

	resp, err := h.data.GetRestaurant(c.Context(), &v1.GetRestaurantRequest{
		Id: id,
	})
	if err != nil {
		if apperrors.DownstreamCode(err) == apperrors.CodeNotFound {
			return apperrors.NotFound("restaurant not found").WithReason("RESTAURANT_NOT_FOUND").WithCause(err)
		}

		return oops.Wrapf(err, "failed to get restaurant")
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"restaurant": resp.GetRestaurant(),
	})
}

func (h *handlers) getRestaurantMenu(c fiber.Ctx) error {
	id, err := uuidParam(c, "id")
	if err != nil {
		return err
	}

	resp, err := h.data.GetMenu(c.Context(), &v1.GetMenuRequest{
		RestaurantId: id,
	})
	if err != nil {
		return oops.Wrapf(err, "failed to get menu")
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"items": resp.GetItems(),
	})
}

type order struct {
	CustomerId   string `json:"customer_id"   validate:"required,uuid"`
	RestaurantId string `json:"restaurant_id" validate:"required,uuid"`
	Items        []struct {
		MenuItemId string `json:"menu_item_id" validate:"required,uuid"`
		Quantity   int32  `json:"quantity"`
	} `json:"items" validate:"dive"`

	DeliveryAddress string `json:"delivery_address"`
}

func (h *handlers) postOrder(c fiber.Ctx) error {
	o := new(order)
	if err := c.Bind().Body(o); err != nil {
		// The fiber module answers a body that does not parse with INVALID_ARGUMENT
		// and one that fails a validate tag with VALIDATION.
		return err
	}

	menu, err := h.data.GetMenu(c.Context(), &v1.GetMenuRequest{
		RestaurantId: o.RestaurantId,
	})
	if err != nil {
		return oops.Wrapf(err, "failed to get menu")
	}

	// Remap order items
	itemMap := make(map[string]int)
	for i, item := range menu.GetItems() {
		itemMap[item.Id] = i
	}

	subtotal := int64(0)
	orderItems := make([]*v1.OrderItemInput, len(o.Items))
	for i, item := range o.Items {
		orderItems[i] = &v1.OrderItemInput{
			MenuItemId: item.MenuItemId,
			Quantity:   item.Quantity,
		}

		menuIndex, ok := itemMap[item.MenuItemId]
		if !ok {
			return apperrors.Validation("order has an item that is not on the restaurant's menu").
				WithField(fmt.Sprintf("items[%d].menu_item_id", i), "not on the menu")
		}

		oi := menu.GetItems()[menuIndex]

		subtotal += int64(item.Quantity) * oi.PriceCents
	}

	tax := int64(float64(subtotal) * taxPercent)
	total := subtotal + deliveryFeeCents + tax

	resp, err := h.data.CreateOrder(c.Context(), &v1.CreateOrderRequest{
		CustomerId:       o.CustomerId,
		RestaurantId:     o.RestaurantId,
		Items:            orderItems,
		DeliveryAddress:  o.DeliveryAddress,
		SubtotalCents:    subtotal,
		DeliveryFeeCents: deliveryFeeCents,
		TaxCents:         tax,
		TotalCents:       total,
	})
	if apperrors.DownstreamCode(err) == apperrors.CodeFailedPrecondition {
		return apperrors.InvalidArgument("unknown customer or restaurant").WithCause(err)
	}
	if err != nil {
		return oops.Wrapf(err, "failed to create order")
	}

	if _, err := h.workflow.StartOrderWorkflow(c.Context(), &v1.StartOrderWorkflowRequest{
		OrderId: resp.GetOrder().GetId(),
	}); err != nil {
		return oops.With("order_id", resp.GetOrder().GetId()).Wrapf(err, "failed to start order workflow")
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"order": resp.GetOrder(),
		"items": resp.GetItems(),
	})
}

func (h *handlers) getOrder(c fiber.Ctx) error {
	id, err := uuidParam(c, "id")
	if err != nil {
		return err
	}

	resp, err := h.data.GetOrder(c.Context(), &v1.GetOrderRequest{
		Id: id,
	})
	if err != nil {
		if apperrors.DownstreamCode(err) == apperrors.CodeNotFound {
			return apperrors.NotFound("order not found").WithReason("ORDER_NOT_FOUND").WithCause(err)
		}

		return oops.Wrapf(err, "failed to get order")
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"order":      resp.GetOrder(),
		"items":      resp.GetItems(),
		"restaurant": resp.GetRestaurant(),
		"customer":   resp.GetCustomer(),
	})
}

func (h *handlers) getCustomerOrders(c fiber.Ctx) error {
	id, err := uuidParam(c, "id")
	if err != nil {
		return err
	}

	resp, err := h.data.ListCustomerOrders(c.Context(), &v1.ListCustomerOrdersRequest{
		CustomerId: id,
		Limit:      uint64(fiber.Query[int](c, "limit", 20)),
		Offset:     uint64(fiber.Query[int](c, "offset", 0)),
	})
	if err != nil {
		return oops.Wrapf(err, "failed to list customer orders")
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"orders": resp.GetOrders(),
		"total":  resp.GetTotal(),
	})
}

// fiber:context-methods migrated
