package orderbook

import (
	"fmt"

	"github.com/Murlokich/Dixchange/internal/domain/entity"
	"github.com/google/uuid"
	"github.com/pkg/errors"
)

var (
	ErrInvalidReduceQuantity = errors.New("Reduce quantity must be positive")
	ErrOrderOverReduce       = errors.New("Reduce for more than remaining quantity called for order")
	ErrReplaceUnknownOrder   = errors.New("Replace called for an order that is not in the book")
)

type Book struct {
	// A book matches a single market pair, so the pair is held once here instead of
	// being repeated on every order and trade.
	pair   entity.Pair
	asks   bookSide
	bids   bookSide
	orders map[uuid.UUID]*Order // resting orders by id; each order links to its price level (Order.level)
}

// Pair returns the market pair this book matches.
func (b *Book) Pair() entity.Pair {
	return b.pair
}

// Matches the orders and forms the trades; If Order cannot be fully filled immediately
// appends it to the appropriate resting queue. The order is taken by value: the book allocates its own copy only
// if the order rests, so an order that fills on arrival costs no allocation.
func (b *Book) AddOrder(order Order) ([]Trade, error) {
	trades := make([]Trade, 0)
	oppositeSide := b.oppositeSide(order.Side)

	for !order.IsFilled() {
		bestPrice, bestLevel, ok := oppositeSide.best()
		// the opposite side has no price levels left
		if !ok {
			break
		}
		if !order.IsSatisfactoryPrice(bestPrice) {
			break
		}
		var err error
		trades, err = b.createTradesForPriceLevel(bestPrice, bestLevel, &order, trades, oppositeSide)
		if err != nil {
			return nil, errors.Wrap(err, "create trades for price level")
		}
	}
	// no more trades can be produced
	if order.IsFilled() {
		return trades, nil
	}
	b.insertRestingOrder(order)
	return trades, nil
}

func (b *Book) CancelOrder(id uuid.UUID) (bool, error) {
	order, ok := b.orders[id]
	if !ok {
		return false, nil
	}
	level := order.level
	level.remove(order)
	delete(b.orders, id)
	if !level.empty() {
		return true, nil
	}
	// if it was last order - delete price level
	if !b.sameSide(order.Side).delete(order.Price) {
		return false, fmt.Errorf("delete price level: %d", order.Price)
	}
	return true, nil
}

// Reduce lowers the remaining quantity of a resting order by quantity, keeping its place in the queue
// (a partial cancel). Reducing by the whole remaining quantity cancels the order. Returns false if the
// order is not in the book. Used for replaying feed data in tests; not part of the business logic.
func (b *Book) Reduce(id uuid.UUID, quantity int64) (bool, error) {
	order, ok := b.orders[id]
	if !ok {
		return false, nil
	}
	switch {
	case quantity <= 0:
		return false, ErrInvalidReduceQuantity
	case quantity > order.RemainingQuantity:
		return false, ErrOrderOverReduce
	case quantity == order.RemainingQuantity:
		return b.CancelOrder(id)
	}
	order.RemainingQuantity -= quantity
	return true, nil
}

// Replace cancels the resting order id and adds order in its place: the new order goes through normal matching
// and, if not fully filled, rests at the back of its price level's queue. Returns the trades produced by the add.
// Used for replaying feed data in tests; not part of the business logic.
// TODO: think of atomicity (if the add fails, the cancelled order is already gone).
func (b *Book) Replace(id uuid.UUID, order Order) ([]Trade, error) {
	ok, err := b.CancelOrder(id)
	if err != nil {
		return nil, errors.Wrap(err, "cancel replaced order")
	}
	if !ok {
		return nil, ErrReplaceUnknownOrder
	}
	trades, err := b.AddOrder(order)
	if err != nil {
		return nil, errors.Wrap(err, "add replacing order")
	}
	return trades, nil
}

// GetBestPriceLevelStats returns the price, total size and order count of the best bid and the best ask;
// an empty side is the zero value. Used for checking replays against the Nasdaq BBO table in tests.
func (b *Book) GetBestPriceLevelStats() BestPriceLevelStats {
	var stats BestPriceLevelStats
	if price, level, ok := b.bids.best(); ok {
		stats.BestBid = level.GetStats(price)
	}
	if price, level, ok := b.asks.best(); ok {
		stats.BestAsk = level.GetStats(price)
	}
	return stats
}

// GetDepth returns the number of price levels on each side: the bids first, then the asks (the order of
// GetBestPriceLevelStats). Used for describing the book in replays and tests.
func (b *Book) GetDepth() (int, int) {
	return b.bids.levels.Len(), b.asks.levels.Len()
}

// GetOrdersCount returns the number of orders resting in the book, on both sides together. Used for describing the
// book in replays and tests.
func (b *Book) GetOrdersCount() int {
	return len(b.orders)
}

// NewBook creates an empty book for pair on top of the given price-level structures, one per side. They must be
// empty (each side's cached best level starts empty) and two different instances; the book owns them from now on.
func NewBook(pair entity.Pair, asks, bids PriceLevels) *Book {
	return &Book{
		pair:   pair,
		asks:   bookSide{levels: asks, bestIsMax: false},
		bids:   bookSide{levels: bids, bestIsMax: true},
		orders: make(map[uuid.UUID]*Order),
	}
}

// returns pointer to the requested side.
func (b *Book) sameSide(side Side) *bookSide {
	if side == Buy {
		return &b.bids
	}
	return &b.asks
}

// returns pointer to the opposite of the requested side.
func (b *Book) oppositeSide(side Side) *bookSide {
	if side == Buy {
		return &b.asks
	}
	return &b.bids
}

// Takes resting order and new one and creates trade with
// min quanity and resting order's price and updates the orders state.
func executeTrade(restingOrder *Order, newOrder *Order) (Trade, error) {
	var askOrder, bidOrder *Order
	// determine which order is ask and bid
	if restingOrder.Side == Buy {
		askOrder, bidOrder = newOrder, restingOrder
	} else {
		askOrder, bidOrder = restingOrder, newOrder
	}
	// form the trade with resting order price and min quantity
	tradeQuantity := min(restingOrder.RemainingQuantity, newOrder.RemainingQuantity)
	// update orders
	if err := restingOrder.Fill(tradeQuantity); err != nil {
		return Trade{}, errors.Wrap(err, "resting order fill")
	}
	if err := newOrder.Fill(tradeQuantity); err != nil {
		return Trade{}, errors.Wrap(err, "new order fill")
	}
	return Trade{
		Ask: entity.TradeParty{
			OrderID:    askOrder.ID,
			UserID:     askOrder.UserID,
			OrderPrice: askOrder.Price,
		},
		Bid: entity.TradeParty{
			OrderID:    bidOrder.ID,
			UserID:     bidOrder.UserID,
			OrderPrice: bidOrder.Price,
		},
		Price:    restingOrder.Price,
		Quantity: tradeQuantity,
	}, nil
}

// insertRestingOrder stores the order at the back of its price level's queue. This is the book's only allocation of an
// order: the copy escapes to the heap here, and only for orders that rest.
func (b *Book) insertRestingOrder(order Order) {
	resting := &order
	sameSide := b.sameSide(resting.Side)
	level, ok := sameSide.get(resting.Price)
	// price level doesn't exist on this side, create a new one
	if !ok {
		level = &PriceLevel{head: nil, tail: nil}
		sameSide.put(resting.Price, level)
	}
	// add the order to the end of the level's queue
	level.pushBack(resting)
	_, ok = b.orders[resting.ID]
	if ok {
		panic(fmt.Sprintf("same order id: %s", resting.ID))
	}
	b.orders[resting.ID] = resting
}

// Iterates over price level and creates trades; created for main matching function simplification;
// Must be used only on already matched price level (this function doesn't intend to check matching condition).
func (b *Book) createTradesForPriceLevel(
	bestPrice int64,
	bestLevel *PriceLevel,
	order *Order,
	trades []Trade,
	oppositeSide *bookSide,
) ([]Trade, error) {
	// iterate within price level
	for !bestLevel.empty() && !order.IsFilled() {
		// first order in the queue
		topOrder := bestLevel.head
		trade, err := executeTrade(topOrder, order)
		if err != nil {
			return nil, errors.Wrap(err, "executeTrade")
		}
		trades = append(trades, trade)
		// if resting order was filled - remove from the order book
		if topOrder.IsFilled() {
			bestLevel.remove(topOrder)
			delete(b.orders, topOrder.ID)
		}
	}
	// if best price level was fully exhausted - delete it
	if bestLevel.empty() {
		oppositeSide.delete(bestPrice)
	}
	return trades, nil
}
