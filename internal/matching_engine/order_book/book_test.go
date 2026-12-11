package orderbook

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/Murlokich/Dixchange/ds/googlebtree"
	"github.com/Murlokich/Dixchange/internal/domain/entity"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	noTrades = []Trade{}    //nolint:gochecknoglobals // acceptable in test
	testPair = entity.Pair{ //nolint:gochecknoglobals // acceptable in test
		ID:        1,
		Base:      entity.Symbol{ID: 1, Code: "USD", Precision: 2},
		Quote:     entity.Symbol{ID: 2, Code: "KCN", Precision: 0},
		LotSize:   1,
		PriceTick: 1,
	}
)

// testDegree is the B-tree degree of the test books (the config default).
const testDegree = 8

// newTestBook creates an empty book on google/btree, the structure the app uses.
func newTestBook() *Book {
	return NewBook(testPair,
		googlebtree.New[int64, *PriceLevel](testDegree),
		googlebtree.New[int64, *PriceLevel](testDegree))
}

type testCase struct {
	steps          []step
	finalBookState finalBookState
}

type step struct {
	order          *Order
	cancelID       *uuid.UUID
	wantTrades     []Trade
	topAskQuantity *int64 // if nil - don't check it
	topBidQuantity *int64 // if nil - don't check it
}

type finalBookState struct {
	asksShape map[int64]int // map from price level to number of orders
	bidsShape map[int64]int // map from price level to number of orders
	orderIDs  []uuid.UUID
}

type orderInput struct {
	side     Side
	price    int64
	quantity int64
}

// This test inserts 9 sell orders across three different price leves: [78, 79, 80]
// Then appends big limit order with price 81 - having exceeding quantity over all existing orders
// Expected to match all the appended orders, clear the order book and keep single resting buying order.
func TestBook_AddOrder_BigOrderMatchesMultiplePriceLevels(t *testing.T) {
	orderInputs := []orderInput{
		{
			side:     Sell,
			price:    80,
			quantity: 10,
		},
		{
			side:     Sell,
			price:    80,
			quantity: 15,
		}, {
			side:     Sell,
			price:    80,
			quantity: 1,
		},
		{
			side:     Sell,
			price:    80,
			quantity: 7,
		},
		{
			side:     Sell,
			price:    79,
			quantity: 10,
		},
		{
			side:     Sell,
			price:    79,
			quantity: 10,
		},
		{
			side:     Sell,
			price:    78,
			quantity: 10,
		},
		{
			side:     Sell,
			price:    78,
			quantity: 5,
		},
		{
			side:     Sell,
			price:    78,
			quantity: 2,
		},
		{
			side:     Buy,
			price:    81,
			quantity: 100,
		},
	}
	orders := prepOrders(orderInputs)

	steps := make([]step, 10)
	for i := range 9 {
		steps[i] = step{
			order:      orders[i],
			wantTrades: noTrades,
		}
	}
	// price priority: level 78 first (indices 6,7,8), then 79 (4,5), then 80 (0,1,2,3)
	matchOrder := []int{6, 7, 8, 4, 5, 0, 1, 2, 3}
	wantTrades := make([]Trade, len(matchOrder))
	for i, idx := range matchOrder {
		wantTrades[i] = Trade{
			Ask: entity.TradeParty{
				OrderID:    orders[idx].ID,
				UserID:     orders[idx].UserID,
				OrderPrice: orders[idx].Price,
			},
			Bid: entity.TradeParty{
				OrderID:    orders[9].ID,
				UserID:     orders[9].UserID,
				OrderPrice: orders[9].Price,
			},
			Price:    orderInputs[idx].price,
			Quantity: orderInputs[idx].quantity,
		}
	}
	steps[9] = step{
		order:          orders[9],
		wantTrades:     wantTrades,
		topBidQuantity: new(int64(30)),
	}

	tc := testCase{
		steps: steps,
		finalBookState: finalBookState{
			asksShape: map[int64]int{},
			bidsShape: map[int64]int{orders[9].Price: 1},
			orderIDs:  []uuid.UUID{orders[9].ID},
		},
	}

	testSteps(t, &tc)
}

// Create one big buy order
// Create multiple small sell orders to match big one
// End with two non-matching orders and remaining big one.
func TestBook_AddOrder_RestingBigOrderMatchesMultipleSmall(t *testing.T) {
	orderInputs := []orderInput{
		{
			side:     Buy,
			price:    90,
			quantity: 400,
		},
	}

	// create two orders of 10 and 20 quantity across price levels [85, ..., 91]
	for price := 91; price >= 85; price-- {
		orderInputs = append(orderInputs,
			orderInput{
				side:     Sell,
				price:    int64(price),
				quantity: 10,
			},
			orderInput{
				side:     Sell,
				price:    int64(price),
				quantity: 20,
			},
		)
	}

	orders := prepOrders(orderInputs)
	steps := make([]step, len(orders))
	// create big buy order
	steps[0] = step{
		order:      orders[0],
		wantTrades: noTrades,
	}
	// first two orders with price 91 - no match
	steps[1], steps[2] = step{
		order:      orders[1],
		wantTrades: noTrades,
	}, step{
		order:      orders[2],
		wantTrades: noTrades,
	}

	bigOrderRemainingQuantity := []int64{390, 370, 360, 340, 330, 310, 300, 280, 270, 250, 240, 220}
	// create steps for matching small orders
	for i := 3; i < len(orders); i++ {
		steps[i] = step{
			order: orders[i],
			wantTrades: []Trade{
				{
					Ask: entity.TradeParty{
						OrderID:    orders[i].ID,
						UserID:     orders[i].UserID,
						OrderPrice: orders[i].Price,
					},
					Bid: entity.TradeParty{
						OrderID:    orders[0].ID,
						UserID:     orders[0].UserID,
						OrderPrice: orders[0].Price,
					},
					Price:    orders[0].Price,
					Quantity: orders[i].RemainingQuantity,
				},
			},
			topBidQuantity: &bigOrderRemainingQuantity[i-3],
		}
	}

	tc := testCase{
		steps: steps,
		finalBookState: finalBookState{
			asksShape: map[int64]int{orders[1].Price: 2},
			bidsShape: map[int64]int{orders[0].Price: 1},
			orderIDs:  []uuid.UUID{orders[0].ID, orders[1].ID, orders[2].ID},
		},
	}

	testSteps(t, &tc)
}

// Create multiple resting orders on the same price level
// Validate that orders are filled in FIFO order.
func TestBook_AddOrder_FIFO(t *testing.T) {
	const (
		fixedPrice          = 100
		fixedQuantity       = 10
		ordersPerSideNumber = 10
	)

	orderInputs := make([]orderInput, ordersPerSideNumber*2)
	for i := range ordersPerSideNumber {
		orderInputs[i] = orderInput{
			side:     Buy,
			price:    fixedPrice,
			quantity: fixedQuantity,
		}
	}
	for i := range ordersPerSideNumber {
		orderInputs[ordersPerSideNumber+i] = orderInput{
			side:     Sell,
			price:    fixedPrice,
			quantity: fixedQuantity,
		}
	}

	orders := prepOrders(orderInputs)
	steps := make([]step, ordersPerSideNumber*2)

	// buy steps
	for i := range ordersPerSideNumber {
		steps[i] = step{
			order:      orders[i],
			wantTrades: noTrades,
		}
	}
	// sell steps
	for i := range ordersPerSideNumber {
		steps[ordersPerSideNumber+i] = step{
			order: orders[ordersPerSideNumber+i],
			wantTrades: []Trade{
				{
					Ask: entity.TradeParty{
						OrderID:    orders[ordersPerSideNumber+i].ID,
						UserID:     orders[ordersPerSideNumber+i].UserID,
						OrderPrice: orders[ordersPerSideNumber+i].Price,
					},
					Bid: entity.TradeParty{
						OrderID:    orders[i].ID,
						UserID:     orders[i].UserID,
						OrderPrice: orders[i].Price,
					},
					Price:    fixedPrice,
					Quantity: fixedQuantity,
				},
			},
		}
	}

	tc := testCase{
		steps: steps,
		finalBookState: finalBookState{
			asksShape: nil,
			bidsShape: nil,
			orderIDs:  nil,
		},
	}

	testSteps(t, &tc)
}

// Create two orders on the same price level
// Cancel one of the orders
// Check that price level remained.
func TestBook_AddOrder_CancelOrder_PriceLevelSurvives(t *testing.T) {
	const (
		fixedPrice    = 100
		fixedQuantity = 10
	)

	orderInputs := []orderInput{
		{
			side:     Sell,
			price:    fixedPrice,
			quantity: fixedQuantity,
		},
		{
			side:     Sell,
			price:    fixedPrice,
			quantity: fixedQuantity,
		},
	}

	orders := prepOrders(orderInputs)
	steps := make([]step, len(orders)+1)
	for i := range orders {
		steps[i] = step{
			order:      orders[i],
			wantTrades: noTrades,
		}
	}
	steps[len(steps)-1] = step{
		cancelID: &orders[0].ID,
	}
	tc := testCase{
		steps: steps,
		finalBookState: finalBookState{
			asksShape: map[int64]int{orders[1].Price: 1},
			bidsShape: nil,
			orderIDs:  []uuid.UUID{orders[1].ID},
		},
	}
	testSteps(t, &tc)
}

// Create two orders on the same price level
// Cancel both of them
// Check that book is clear.
func TestBook_AddOrder_CancelOrder_PriceLevelRemoved(t *testing.T) {
	const (
		fixedPrice    = 100
		fixedQuantity = 10
	)

	orderInputs := []orderInput{
		{
			side:     Sell,
			price:    fixedPrice,
			quantity: fixedQuantity,
		},
		{
			side:     Sell,
			price:    fixedPrice,
			quantity: fixedQuantity,
		},
	}

	orders := prepOrders(orderInputs)
	steps := make([]step, len(orders)*2)
	for i := range orders {
		steps[i] = step{
			order:      orders[i],
			wantTrades: noTrades,
		}
	}
	for i := range orders {
		steps[len(orders)+i] = step{
			cancelID: &orders[i].ID,
		}
	}

	tc := testCase{
		steps: steps,
		finalBookState: finalBookState{
			asksShape: nil,
			bidsShape: nil,
			orderIDs:  nil,
		},
	}
	testSteps(t, &tc)
}

// Create multiple buy/sell orders with not matching prices
// Expected not to see any trades as a result.
func TestBook_AddOrder_NonMatchingOrders(t *testing.T) {
	const fixedQuantity = 10

	buyPrices := []int64{200, 201, 205, 210, 211}
	mxBuyPrice := slices.Max(buyPrices) + 1
	ordersPerSideNumber := len(buyPrices) * 2

	orderInputs := make([]orderInput, 0, ordersPerSideNumber*2)
	for _, price := range buyPrices {
		for range 2 {
			orderInputs = append(orderInputs,
				orderInput{
					side:     Buy,
					price:    price,
					quantity: fixedQuantity,
				},
				orderInput{
					side:     Sell,
					price:    mxBuyPrice,
					quantity: fixedQuantity,
				})
		}
	}
	orders := prepOrders(orderInputs)
	steps := make([]step, ordersPerSideNumber*2)
	for i := range steps {
		steps[i] = step{
			order:      orders[i],
			wantTrades: noTrades,
		}
	}
	bidsShape := map[int64]int{}
	for _, price := range buyPrices {
		bidsShape[price] = 2
	}
	orderIDs := make([]uuid.UUID, len(orders))
	for i := range orders {
		orderIDs[i] = orders[i].ID
	}
	tc := testCase{
		steps: steps,
		finalBookState: finalBookState{
			asksShape: map[int64]int{mxBuyPrice: ordersPerSideNumber},
			bidsShape: bidsShape,
			orderIDs:  orderIDs,
		},
	}
	testSteps(t, &tc)
}

func TestBook_CancelOrder_DoubleCancellation(t *testing.T) {
	book := newTestBook()
	id, err := uuid.NewV7()
	require.NoError(t, err)
	order := Order{
		ID:                id,
		Side:              Buy,
		Price:             80,
		RemainingQuantity: 10,
	}
	trades, err := book.AddOrder(order)
	require.NoError(t, err)
	require.Empty(t, trades)

	ok, err := book.CancelOrder(order.ID)
	require.NoError(t, err)
	assert.True(t, ok)

	ok, err = book.CancelOrder(order.ID)
	require.NoError(t, err)
	assert.False(t, ok)
}

// Two orders on the same price level; partially reduce the first one.
// It keeps its place at the front of the queue with the reduced quantity, and the next match uses it.
func TestBook_Reduce_Partial(t *testing.T) {
	const fixedPrice = 100

	book := newTestBook()
	orders := prepOrders([]orderInput{
		{side: Sell, price: fixedPrice, quantity: 10},
		{side: Sell, price: fixedPrice, quantity: 10},
	})
	for _, order := range orders {
		addRestingOrder(t, book, order)
	}

	ok, err := book.Reduce(orders[0].ID, 3)
	require.NoError(t, err)
	require.True(t, ok)

	checkStepTopSideQuantity(t, *book, 7, Sell)
	level, ok := book.asks.levels.Get(fixedPrice)
	require.True(t, ok)
	assert.Equal(t, 2, level.GetStats(fixedPrice).Count)
	assert.ElementsMatch(t, []uuid.UUID{orders[0].ID, orders[1].ID}, slices.Collect(maps.Keys(book.orders)))

	// An incoming buy for 7 consumes exactly the reduced first order.
	buy := prepOrders([]orderInput{{side: Buy, price: fixedPrice, quantity: 7}})[0]
	trades, err := book.AddOrder(*buy)
	require.NoError(t, err)
	require.Len(t, trades, 1)
	assert.Equal(t, orders[0].ID, trades[0].Ask.OrderID)
	assert.Equal(t, int64(7), trades[0].Quantity)
	checkStepTopSideQuantity(t, *book, 10, Sell)
}

// Reducing by the whole remaining quantity cancels the order; its price level goes away with it.
func TestBook_Reduce_WholeQuantityCancels(t *testing.T) {
	book := newTestBook()
	order := prepOrders([]orderInput{{side: Buy, price: 100, quantity: 10}})[0]
	addRestingOrder(t, book, order)

	ok, err := book.Reduce(order.ID, 10)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Empty(t, book.orders)
	assert.Equal(t, 0, book.bids.levels.Len())
}

// Zero, negative and more than the remaining quantity are rejected and leave the book unchanged.
func TestBook_Reduce_InvalidQuantity(t *testing.T) {
	const remaining = 10

	tests := []struct {
		name     string
		quantity int64
		wantErr  error
	}{
		{name: "zero", quantity: 0, wantErr: ErrInvalidReduceQuantity},
		{name: "negative", quantity: -1, wantErr: ErrInvalidReduceQuantity},
		{name: "more than remaining", quantity: remaining + 1, wantErr: ErrOrderOverReduce},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			book := newTestBook()
			order := prepOrders([]orderInput{{side: Sell, price: 100, quantity: remaining}})[0]
			addRestingOrder(t, book, order)

			ok, err := book.Reduce(order.ID, tt.quantity)
			require.ErrorIs(t, err, tt.wantErr)
			assert.False(t, ok)
			assert.Equal(t, int64(remaining), book.orders[order.ID].RemainingQuantity)
			assert.Contains(t, book.orders, order.ID)
			assert.Equal(t, 1, book.asks.levels.Len())
		})
	}
}

func TestBook_Reduce_UnknownOrder(t *testing.T) {
	book := newTestBook()
	id, err := uuid.NewV7()
	require.NoError(t, err)

	ok, err := book.Reduce(id, 1)
	require.NoError(t, err)
	assert.False(t, ok)
}

// Two asks on the same price level; replace the first one at the same price.
// The replacement loses the queue position: it rests behind the order that was second.
func TestBook_Replace_LosesQueuePosition(t *testing.T) {
	const fixedPrice = 100

	book := newTestBook()
	orders := prepOrders([]orderInput{
		{side: Sell, price: fixedPrice, quantity: 10},
		{side: Sell, price: fixedPrice, quantity: 20},
		{side: Sell, price: fixedPrice, quantity: 5}, // replacement of the first order
	})
	addRestingOrder(t, book, orders[0])
	addRestingOrder(t, book, orders[1])

	trades, err := book.Replace(orders[0].ID, *orders[2])
	require.NoError(t, err)
	assert.Empty(t, trades)

	checkStepTopSideQuantity(t, *book, 20, Sell)
	level, ok := book.asks.levels.Get(fixedPrice)
	require.True(t, ok)
	assert.Equal(t, 2, level.GetStats(fixedPrice).Count)
	assert.ElementsMatch(t, []uuid.UUID{orders[1].ID, orders[2].ID}, slices.Collect(maps.Keys(book.orders)))
}

// Replace one ask at a new price: its old price level goes away and the new one holds the replacement.
func TestBook_Replace_ToNewPriceLevel(t *testing.T) {
	book := newTestBook()
	orders := prepOrders([]orderInput{
		{side: Sell, price: 100, quantity: 10},
		{side: Sell, price: 101, quantity: 10},
	})
	addRestingOrder(t, book, orders[0])

	trades, err := book.Replace(orders[0].ID, *orders[1])
	require.NoError(t, err)
	assert.Empty(t, trades)

	_, ok := book.asks.levels.Get(100)
	assert.False(t, ok)
	level, ok := book.asks.levels.Get(101)
	require.True(t, ok)
	assert.Equal(t, 1, level.GetStats(101).Count)
	assert.ElementsMatch(t, []uuid.UUID{orders[1].ID}, slices.Collect(maps.Keys(book.orders)))
}

// A resting bid at 100 and an ask at 105; the ask is replaced by an ask at 100.
// The replacement crosses the bid and matches like any incoming order; Replace returns its trades.
func TestBook_Replace_CrossingReplacementTrades(t *testing.T) {
	book := newTestBook()
	orders := prepOrders([]orderInput{
		{side: Buy, price: 100, quantity: 10},
		{side: Sell, price: 105, quantity: 4},
		{side: Sell, price: 100, quantity: 4}, // replacement of the ask
	})
	addRestingOrder(t, book, orders[0])
	addRestingOrder(t, book, orders[1])

	trades, err := book.Replace(orders[1].ID, *orders[2])
	require.NoError(t, err)
	require.Len(t, trades, 1)
	assert.Equal(t, orders[0].ID, trades[0].Bid.OrderID)
	assert.Equal(t, orders[2].ID, trades[0].Ask.OrderID)
	assert.Equal(t, int64(100), trades[0].Price)
	assert.Equal(t, int64(4), trades[0].Quantity)

	checkStepTopSideQuantity(t, *book, 6, Buy)
	assert.Equal(t, 0, book.asks.levels.Len())
	assert.ElementsMatch(t, []uuid.UUID{orders[0].ID}, slices.Collect(maps.Keys(book.orders)))
}

// Replacing an order that is not in the book is an error, and the replacement is not added.
func TestBook_Replace_UnknownOrder(t *testing.T) {
	book := newTestBook()
	id, err := uuid.NewV7()
	require.NoError(t, err)
	replacement := prepOrders([]orderInput{{side: Sell, price: 100, quantity: 10}})[0]

	trades, err := book.Replace(id, *replacement)
	require.ErrorIs(t, err, ErrReplaceUnknownOrder)
	assert.Nil(t, trades)
	assert.Empty(t, book.orders)
	assert.Equal(t, 0, book.asks.levels.Len())
}

// An empty book has no best levels: both sides are the zero value, like an empty side in the BBO table.
func TestBook_GetBestPriceLevelStats_EmptyBook(t *testing.T) {
	book := newTestBook()

	stats := book.GetBestPriceLevelStats()
	assert.Equal(t, BestPriceLevelStats{}, stats)
}

// Only bids in the book: the ask side is the zero value.
func TestBook_GetBestPriceLevelStats_OneSideEmpty(t *testing.T) {
	book := newTestBook()
	addRestingOrder(t, book, prepOrders([]orderInput{{side: Buy, price: 100, quantity: 10}})[0])

	stats := book.GetBestPriceLevelStats()
	assert.Equal(t, PriceLevelStats{Price: 100, Size: 10, Count: 1}, stats.BestBid)
	assert.Equal(t, PriceLevelStats{}, stats.BestAsk)
}

// Two levels on each side: the stats come from the top level only, with the sizes summed and the orders counted.
// Afterwards a partial fill and a reduce lower the best bid's size, and using up the best ask level makes the
// next level the best one.
func TestBook_GetBestPriceLevelStats_TopLevels(t *testing.T) {
	book := newTestBook()
	orders := prepOrders([]orderInput{
		{side: Buy, price: 100, quantity: 10},
		{side: Buy, price: 100, quantity: 5},
		{side: Buy, price: 99, quantity: 7},
		{side: Sell, price: 105, quantity: 3},
		{side: Sell, price: 106, quantity: 8},
	})
	for _, order := range orders {
		addRestingOrder(t, book, order)
	}

	stats := book.GetBestPriceLevelStats()
	assert.Equal(t, BestPriceLevelStats{
		BestBid: PriceLevelStats{Price: 100, Size: 15, Count: 2},
		BestAsk: PriceLevelStats{Price: 105, Size: 3, Count: 1},
	}, stats)

	// A sell for 4 at 100 fills part of the first bid (10 -> 6), then the second bid is reduced by 2 (5 -> 3).
	sell := prepOrders([]orderInput{{side: Sell, price: 100, quantity: 4}})[0]
	trades, err := book.AddOrder(*sell)
	require.NoError(t, err)
	require.Len(t, trades, 1)
	ok, err := book.Reduce(orders[1].ID, 2)
	require.NoError(t, err)
	require.True(t, ok)

	// A buy for 3 at 105 uses up the best ask level, so 106 becomes the best ask.
	buy := prepOrders([]orderInput{{side: Buy, price: 105, quantity: 3}})[0]
	trades, err = book.AddOrder(*buy)
	require.NoError(t, err)
	require.Len(t, trades, 1)

	stats = book.GetBestPriceLevelStats()
	assert.Equal(t, BestPriceLevelStats{
		BestBid: PriceLevelStats{Price: 100, Size: 9, Count: 2},
		BestAsk: PriceLevelStats{Price: 106, Size: 8, Count: 1},
	}, stats)
}

// An empty book has no levels and no orders.
func TestBook_GetDepthAndOrdersCount_EmptyBook(t *testing.T) {
	book := newTestBook()

	bids, asks := book.GetDepth()
	assert.Equal(t, 0, bids)
	assert.Equal(t, 0, asks)
	assert.Equal(t, 0, book.GetOrdersCount())
}

// The depth counts price levels per side and the orders count counts orders on both sides; both follow adds, a fill
// that uses up a level, a partial fill, a cancel and a reduce.
func TestBook_GetDepthAndOrdersCount(t *testing.T) {
	book := newTestBook()
	orders := prepOrders([]orderInput{
		{side: Buy, price: 100, quantity: 10},
		{side: Buy, price: 100, quantity: 5},
		{side: Buy, price: 99, quantity: 7},
		{side: Sell, price: 105, quantity: 3},
		{side: Sell, price: 106, quantity: 8},
	})
	for _, order := range orders {
		addRestingOrder(t, book, order)
	}
	assertDepthAndCount(t, book, 2, 2, 5)

	// A buy for 3 at 105 uses up the 105 ask level and does not rest.
	buy := prepOrders([]orderInput{{side: Buy, price: 105, quantity: 3}})[0]
	trades, err := book.AddOrder(*buy)
	require.NoError(t, err)
	require.Len(t, trades, 1)
	assertDepthAndCount(t, book, 2, 1, 4)

	// A sell for 4 at 100 fills part of the first bid: no level or order goes away.
	sell := prepOrders([]orderInput{{side: Sell, price: 100, quantity: 4}})[0]
	trades, err = book.AddOrder(*sell)
	require.NoError(t, err)
	require.Len(t, trades, 1)
	assertDepthAndCount(t, book, 2, 1, 4)

	// Cancelling the only bid at 99 removes its level; reducing a bid at 100 by all of it removes the order only.
	ok, err := book.CancelOrder(orders[2].ID)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = book.Reduce(orders[1].ID, 5)
	require.NoError(t, err)
	require.True(t, ok)
	assertDepthAndCount(t, book, 1, 1, 2)
}

func assertDepthAndCount(t *testing.T, book *Book, wantBids, wantAsks, wantOrders int) {
	t.Helper()
	bids, asks := book.GetDepth()
	assert.Equal(t, wantBids, bids, "bid levels")
	assert.Equal(t, wantAsks, asks, "ask levels")
	assert.Equal(t, wantOrders, book.GetOrdersCount(), "orders")
}

// Adds an order that is expected to rest in the book without matching anything.
func addRestingOrder(t *testing.T, book *Book, order *Order) {
	t.Helper()
	trades, err := book.AddOrder(*order)
	require.NoError(t, err)
	require.Empty(t, trades)
}

// Main logic which checks order book state after each step and its final state.
func testSteps(t *testing.T, tc *testCase) {
	book := newTestBook()

	for i, step := range tc.steps {
		t.Run(fmt.Sprintf("step %d", i), func(t *testing.T) {
			if step.cancelID != nil {
				ok, err := book.CancelOrder(*step.cancelID)
				require.NoError(t, err)
				require.True(t, ok)
				return
			}
			trades, err := book.AddOrder(*step.order)
			require.NoError(t, err)
			assert.Equal(t, step.wantTrades, trades)
			if step.topAskQuantity != nil {
				checkStepTopSideQuantity(t, *book, *step.topAskQuantity, Sell)
			}
			if step.topBidQuantity != nil {
				checkStepTopSideQuantity(t, *book, *step.topBidQuantity, Buy)
			}
		})
	}
	assert.Equal(t, len(tc.finalBookState.asksShape), book.asks.levels.Len())
	assert.Equal(t, len(tc.finalBookState.bidsShape), book.bids.levels.Len())
	assert.ElementsMatch(t, tc.finalBookState.orderIDs, slices.Collect(maps.Keys(book.orders)))

	// validate orders number per price level for asks
	for price, orderCount := range tc.finalBookState.asksShape {
		level, ok := book.asks.levels.Get(price)
		require.True(t, ok)
		require.Equal(t, orderCount, level.GetStats(price).Count)
	}
	// validate orders number per price level for asks
	for price, orderCount := range tc.finalBookState.bidsShape {
		level, ok := book.bids.levels.Get(price)
		require.True(t, ok)
		require.Equal(t, orderCount, level.GetStats(price).Count)
	}
}

// Checks if top order from the appropriate resting side has correct remaining quantity
func checkStepTopSideQuantity(t *testing.T, book Book, quantity int64, side Side) {
	restingOrders := book.sameSide(side)
	_, level, ok := restingOrders.best()
	require.True(t, ok)
	require.NotNil(t, level.head)
	assert.Equal(t, quantity, level.head.RemainingQuantity)
}

func prepOrders(orderInput []orderInput) []*Order {
	orders := make([]*Order, len(orderInput))
	for i := range orderInput {
		id, _ := uuid.NewV7()
		orders[i] = &Order{
			ID:                id,
			Side:              orderInput[i].side,
			Price:             orderInput[i].price,
			RemainingQuantity: orderInput[i].quantity,
		}
	}
	return orders
}
