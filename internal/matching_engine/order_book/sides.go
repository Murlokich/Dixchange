package orderbook

import (
	"container/list"

	"github.com/Murlokich/Dixchange/ds"
)

type PriceLevel struct {
	Price  int64
	Orders *list.List
}

// PriceLevelStats describes a price level like one side of a Nasdaq BBO row: the price, the total remaining
// quantity of its orders and the number of orders. The zero value stands for an empty side.
type PriceLevelStats struct {
	Price int64
	Size  int64
	Count int
}

// BestPriceLevelStats is the top of the book on both sides, like one row of the Nasdaq BBO table.
type BestPriceLevelStats struct {
	BestBid PriceLevelStats
	BestAsk PriceLevelStats
}

// GetStats returns the level's price, the total remaining quantity of its orders and their number.
// The size is summed over the orders, so the cost grows with the number of orders in the level.
func (pl PriceLevel) GetStats() (PriceLevelStats, error) {
	var size int64
	for node := pl.Orders.Front(); node != nil; node = node.Next() {
		order, ok := node.Value.(*Order)
		if !ok {
			return PriceLevelStats{}, ErrInvalidTypeInList
		}
		size += order.RemainingQuantity
	}
	return PriceLevelStats{Price: pl.Price, Size: size, Count: pl.Orders.Len()}, nil
}

// PriceLevels is the price-level structure of one side of the book: price -> queue of the orders resting at that
// price, oldest first. Any ds.OrderedMap fits; the book is built with one per side (see NewBook).
type PriceLevels = ds.OrderedMap[int64, *list.List]

// bookSide is one side of the book: its price levels and which end of them is the best price (the lowest ask, the
// highest bid). It lets the matching code be the same for both sides.
type bookSide struct {
	levels    PriceLevels
	bestIsMax bool
}

// best returns the side's best price level; false if the side is empty.
func (s *bookSide) best() (PriceLevel, bool) {
	var (
		price  int64
		orders *list.List
		ok     bool
	)
	if s.bestIsMax {
		price, orders, ok = s.levels.Max()
	} else {
		price, orders, ok = s.levels.Min()
	}
	return PriceLevel{Price: price, Orders: orders}, ok
}
