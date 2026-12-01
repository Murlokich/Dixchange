package orderbook

import (
	"cmp"
	"container/list"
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

func less(x, y PriceLevel) bool {
	return cmp.Less(x.Price, y.Price)
}

// Introduced to unify asks and bids structures
// to provide getBestPriceLevel for side agnostic matchOrder method
type bookSide interface {
	getBestPriceLevel() (PriceLevel, bool)

	Len() int
	Get(PriceLevel) (PriceLevel, bool)
	Delete(item PriceLevel) (PriceLevel, bool)
	ReplaceOrInsert(PriceLevel) (PriceLevel, bool)
}
