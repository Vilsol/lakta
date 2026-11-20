package main

import (
	v1 "github.com/Vilsol/lakta/examples/microservices/gen/go/example/v1"
	"github.com/gofiber/fiber/v3"
)

const (
	deliveryFeeCents = 500
	taxPercent       = 0.1 // 10%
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

func (h *handlers) getRestaurants(c fiber.Ctx) error {
	resp, err := h.data.ListRestaurants(c.Context(), &v1.ListRestaurantsRequest{
		Limit:  uint64(fiber.Query[int](c, "limit", 20)),
		Offset: uint64(fiber.Query[int](c, "offset", 0)),
	})
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
			"error": err.Error(),
		})
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"restaurants": resp.GetRestaurants(),
	})
}

func (h *handlers) getRestaurant(c fiber.Ctx) error {
	resp, err := h.data.GetRestaurant(c.Context(), &v1.GetRestaurantRequest{
		Id: c.Params("id"),
	})
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
			"error": err.Error(),
		})
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"restaurant": resp.GetRestaurant(),
	})
}

func (h *handlers) getRestaurantMenu(c fiber.Ctx) error {
	resp, err := h.data.GetMenu(c.Context(), &v1.GetMenuRequest{
		RestaurantId: c.Params("id"),
	})
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
			"error": err.Error(),
		})
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"items": resp.GetItems(),
	})
}

type order struct {
	CustomerId   string `json:"customer_id"`
	RestaurantId string `json:"restaurant_id"`
	Items        []struct {
		MenuItemId string `json:"menu_item_id"`
		Quantity   int32  `json:"quantity"`
	} `json:"items"`
	DeliveryAddress string `json:"delivery_address"`
}

func (h *handlers) postOrder(c fiber.Ctx) error {
	o := new(order)
	if err := c.Bind().Body(o); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"error": err.Error(),
		})
	}

	menu, err := h.data.GetMenu(c.Context(), &v1.GetMenuRequest{
		RestaurantId: o.RestaurantId,
	})
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"error": "menu not found",
		})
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

		oi := menu.GetItems()[itemMap[item.MenuItemId]]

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
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
			"error": err.Error(),
		})
	}

	if _, err := h.workflow.StartOrderWorkflow(c.Context(), &v1.StartOrderWorkflowRequest{
		OrderId: resp.GetOrder().GetId(),
	}); err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
			"error": err.Error(),
		})
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"order": resp.GetOrder(),
		"items": resp.GetItems(),
	})
}

func (h *handlers) getOrder(c fiber.Ctx) error {
	resp, err := h.data.GetOrder(c.Context(), &v1.GetOrderRequest{
		Id: c.Params("id"),
	})
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
			"error": err.Error(),
		})
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"order":      resp.GetOrder(),
		"items":      resp.GetItems(),
		"restaurant": resp.GetRestaurant(),
		"customer":   resp.GetCustomer(),
	})
}

func (h *handlers) getCustomerOrders(c fiber.Ctx) error {
	resp, err := h.data.ListCustomerOrders(c.Context(), &v1.ListCustomerOrdersRequest{
		CustomerId: c.Params("id"),
		Limit:      uint64(fiber.Query[int](c, "limit", 20)),
		Offset:     uint64(fiber.Query[int](c, "offset", 0)),
	})
	if err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
			"error": err.Error(),
		})
	}

	return c.Status(fiber.StatusOK).JSON(fiber.Map{
		"orders": resp.GetOrders(),
		"total":  resp.GetTotal(),
	})
}

// fiber:context-methods migrated
