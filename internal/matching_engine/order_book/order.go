package orderbook

import (
	"errors"

	"github.com/Murlokich/Dixchange/internal/domain/entity"
	"github.com/google/uuid"
)

// Side is the side of the book an order belongs to. The zero value is Sell.
type Side bool

const (
	Buy  Side = true
	Sell Side = false
)

var (
	ErrOrderOverfill = errors.New("Fill for more than remaining quantity called for order")
)

// Order is a limit order as the book sees it. Callers pass it by value; the book allocates its own copy only when the
// order rests. Side is the last field so that it shares its 8-byte word with the padding (80 B in total).
type Order struct {
	ID                uuid.UUID
	UserID            uuid.UUID
	Price             int64
	RemainingQuantity int64

	// Links of the intrusive queue of the price level the order rests in (see PriceLevel); nil while the order
	// is not resting in the book.
	prev, next *Order
	level      *PriceLevel

	Side Side
}

func (o *Order) Fill(quantity int64) error {
	if quantity > o.RemainingQuantity {
		return ErrOrderOverfill
	}
	o.RemainingQuantity -= quantity
	return nil
}

func (o *Order) IsSatisfactoryPrice(price int64) bool {
	if o.Side == Buy {
		return price <= o.Price
	}
	return price >= o.Price
}

func (o *Order) IsFilled() bool {
	return o.RemainingQuantity == 0
}

func NewOrderFromEntity(order entity.Order) Order {
	return Order{
		ID:                order.ID,
		UserID:            order.UserID,
		Price:             order.PricePerUnit,
		RemainingQuantity: order.RemainingQuantity(),
		prev:              nil,
		next:              nil,
		level:             nil,
		Side:              sideFromEntity(order.Side),
	}
}

// sideFromEntity maps the domain side (entity.BuySide or entity.SellSide) to the book's.
func sideFromEntity(side string) Side {
	if side == entity.BuySide {
		return Buy
	}
	return Sell
}
