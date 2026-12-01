package orderbook

import (
	"container/list"
	"fmt"

	"github.com/Murlokich/Dixchange/internal/config"
	"github.com/Murlokich/Dixchange/internal/domain/entity"
	"github.com/google/uuid"
	"github.com/pkg/errors"
)

var (
	ErrInvalidTypeInList      = errors.New("List doesn't store Order type object")
	ErrBestAskInvariantBroken = errors.New("No best ask found inside the loop")
	ErrInvalidReduceQuantity  = errors.New("Reduce quantity must be positive")
	ErrOrderOverReduce        = errors.New("Reduce for more than remaining quantity called for order")
	ErrReplaceUnknownOrder    = errors.New("Replace called for an order that is not in the book")
)

type deletableNode struct {
	node *list.Element
	list *list.List
}

type Book struct {
	// A book matches a single market pair, so the pair is held once here instead of
	// being repeated on every order and trade.
	pair   entity.Pair
	asks   *asks
	bids   *bids
	orders map[uuid.UUID]deletableNode // reverse lookup map to list nodes stored in price levels of asks/bids
}

// Pair returns the market pair this book matches.
func (b *Book) Pair() entity.Pair {
	return b.pair
}

// Matches the orders and forms the trades; If Order cannot be fully filled immediately
// appends it to the appropriate resting queue.
func (b *Book) AddOrder(order *Order) ([]Trade, error) {
	trades := make([]Trade, 0)
	oppositeSide := b.oppositeSide(order.Side)

	for oppositeSide.Len() > 0 && !order.IsFilled() {
		bestPriceLevel, ok := oppositeSide.getBestPriceLevel()
		if !ok {
			return nil, ErrBestAskInvariantBroken
		}
		if !order.IsSatisfactoryPrice(bestPriceLevel.Price) {
			break
		}
		var err error
		trades, err = b.createTradesForPriceLevel(bestPriceLevel, order, trades, oppositeSide)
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
	nodeInfo, ok := b.orders[id]
	if !ok {
		return false, nil
	}
	order, ok := nodeInfo.node.Value.(*Order)
	if !ok {
		return false, ErrInvalidTypeInList
	}
	nodeInfo.list.Remove(nodeInfo.node)
	delete(b.orders, id)
	if nodeInfo.list.Len() > 0 {
		return true, nil
	}
	// if it was last order - delete price level
	_, ok = b.sameSide(order.Side).Delete(PriceLevel{Price: order.Price})
	if !ok {
		return false, fmt.Errorf("delete price level: %d", order.Price)
	}
	return true, nil
}

// Reduce lowers the remaining quantity of a resting order by quantity, keeping its place in the queue
// (a partial cancel). Reducing by the whole remaining quantity cancels the order. Returns false if the
// order is not in the book. Used for replaying feed data in tests; not part of the business logic.
func (b *Book) Reduce(id uuid.UUID, quantity int64) (bool, error) {
	nodeInfo, ok := b.orders[id]
	if !ok {
		return false, nil
	}
	order, ok := nodeInfo.node.Value.(*Order)
	if !ok {
		return false, ErrInvalidTypeInList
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
func (b *Book) Replace(id uuid.UUID, order *Order) ([]Trade, error) {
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
func (b *Book) GetBestPriceLevelStats() (BestPriceLevelStats, error) {
	var stats BestPriceLevelStats
	if bestBid, ok := b.bids.getBestPriceLevel(); ok {
		var err error
		if stats.BestBid, err = bestBid.GetStats(); err != nil {
			return BestPriceLevelStats{}, errors.Wrap(err, "best bid stats")
		}
	}
	if bestAsk, ok := b.asks.getBestPriceLevel(); ok {
		var err error
		if stats.BestAsk, err = bestAsk.GetStats(); err != nil {
			return BestPriceLevelStats{}, errors.Wrap(err, "best ask stats")
		}
	}
	return stats, nil
}

func NewBook(cfg *config.OrderBook, pair entity.Pair) *Book {
	return &Book{
		pair:   pair,
		asks:   newAsks(cfg.B),
		bids:   newBids(cfg.B),
		orders: make(map[uuid.UUID]deletableNode),
	}
}

// returns pointer to the requested side.
func (b *Book) sameSide(side string) bookSide {
	if side == entity.BuySide {
		return b.bids
	}
	return b.asks
}

// returns pointer to the opposite of the requested side.
func (b *Book) oppositeSide(side string) bookSide {
	if side == entity.BuySide {
		return b.asks
	}
	return b.bids
}

// Takes resting order and new one and creates trade with
// min quanity and resting order's price and updates the orders state.
func executeTrade(restingOrder *Order, newOrder *Order) (Trade, error) {
	var askOrder, bidOrder *Order
	// determine which order is ask and bid
	if restingOrder.Side == entity.BuySide {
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

func (b *Book) insertRestingOrder(order *Order) {
	sameSide := b.sameSide(order.Side)
	priceLvl, ok := sameSide.Get(PriceLevel{Price: order.Price})

	var nodeWithNewOrder *list.Element
	// price level doesn't exist in bids, create new one
	if !ok {
		orderList := list.New()
		nodeWithNewOrder = orderList.PushBack(order)
		priceLvl = PriceLevel{order.Price, orderList}
		sameSide.ReplaceOrInsert(priceLvl)
	} else {
		// price level exists, just add order to the end of the list
		nodeWithNewOrder = priceLvl.Orders.PushBack(order)
	}
	_, ok = b.orders[order.ID]
	if ok {
		panic(fmt.Sprintf("same order id: %s", order.ID))
	}
	b.orders[order.ID] = deletableNode{
		node: nodeWithNewOrder,
		list: priceLvl.Orders,
	}
}

// Iterates over price level and creates trades; created for main matching function simplification;
// Must be used only on already matched price level (this function doesn't intend to check matching condition).
func (b *Book) createTradesForPriceLevel(
	bestPriceLevel PriceLevel,
	order *Order,
	trades []Trade,
	oppositeSide bookSide,
) ([]Trade, error) {
	// iterate within price level
	for bestPriceLevel.Orders.Len() > 0 && !order.IsFilled() {
		// extract first order in the queue
		topNode := bestPriceLevel.Orders.Front()
		topOrder, ok := topNode.Value.(*Order)
		if !ok {
			return nil, ErrInvalidTypeInList
		}
		trade, err := executeTrade(topOrder, order)
		if err != nil {
			return nil, errors.Wrap(err, "executeTrade")
		}
		trades = append(trades, trade)
		// if resting order was filled - remove from the order book
		if topOrder.IsFilled() {
			bestPriceLevel.Orders.Remove(topNode)
			delete(b.orders, topOrder.ID)
		}
	}
	// if best price level was fully exhausted - delete it
	if bestPriceLevel.Orders.Len() == 0 {
		oppositeSide.Delete(bestPriceLevel)
	}
	return trades, nil
}
