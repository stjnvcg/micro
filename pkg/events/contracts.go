package events

// Topics. One SNS topic per producing service.
const (
	TopicOrderEvents     = "order-events"
	TopicInventoryEvents = "inventory-events"
)

// Event types.
const (
	TypeOrderCreated   = "order.created"
	TypeOrderCancelled = "order.cancelled"
	TypeOrderConfirmed = "order.confirmed"
	TypeOrderRejected  = "order.rejected"

	TypeInventoryReserved = "inventory.reserved"
	TypeInventoryRejected = "inventory.rejected"
)

type OrderItem struct {
	ProductID      string `json:"product_id"`
	Quantity       int    `json:"quantity"`
	UnitPriceCents int64  `json:"unit_price_cents"`
}

// OrderCreated is published when an order is placed (status PENDING).
type OrderCreated struct {
	OrderID    string      `json:"order_id"`
	UserID     string      `json:"user_id"`
	Items      []OrderItem `json:"items"`
	TotalCents int64       `json:"total_cents"`
}

// OrderCancelled is published when the customer cancels a PENDING order.
type OrderCancelled struct {
	OrderID string `json:"order_id"`
	UserID  string `json:"user_id"`
}

// OrderConfirmed is published when stock was reserved and the order became CONFIRMED.
type OrderConfirmed struct {
	OrderID string `json:"order_id"`
	UserID  string `json:"user_id"`
}

// OrderRejected is published when the order became REJECTED (for example, no stock).
type OrderRejected struct {
	OrderID string `json:"order_id"`
	UserID  string `json:"user_id"`
	Reason  string `json:"reason"`
}

// InventoryReserved is published when all items of an order were reserved.
type InventoryReserved struct {
	OrderID string `json:"order_id"`
}

// InventoryRejected is published when an order could not be reserved.
type InventoryRejected struct {
	OrderID   string `json:"order_id"`
	ProductID string `json:"product_id,omitempty"`
	Reason    string `json:"reason"`
}
