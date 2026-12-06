package orderbook

import (
	"github.com/Murlokich/Dixchange/ds"
)

// PriceLevel is the queue of the orders resting at one price, oldest first: an intrusive doubly linked list through
// the orders' prev/next fields, so a resting order needs no separate list node. The price is not stored here; it is
// the key the level is stored under (and every order's Price).
type PriceLevel struct {
	head, tail *Order
}

// empty reports whether no order rests in the level.
func (pl *PriceLevel) empty() bool {
	return pl.head == nil
}

// pushBack appends order to the back of the queue.
func (pl *PriceLevel) pushBack(order *Order) {
	order.level = pl
	order.prev = pl.tail
	order.next = nil
	if pl.tail == nil {
		pl.head = order
	} else {
		pl.tail.next = order
	}
	pl.tail = order
}

// remove unlinks order, which must rest in this level.
func (pl *PriceLevel) remove(order *Order) {
	if order.prev == nil {
		pl.head = order.next
	} else {
		order.prev.next = order.next
	}
	if order.next == nil {
		pl.tail = order.prev
	} else {
		order.next.prev = order.prev
	}
	order.prev, order.next, order.level = nil, nil, nil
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

// GetStats returns the level's price (the key it is stored under), the total remaining quantity of its orders and
// their number. It walks the queue, so the cost grows with the number of orders in the level.
func (pl *PriceLevel) GetStats(price int64) PriceLevelStats {
	stats := PriceLevelStats{Price: price, Size: 0, Count: 0}
	for order := pl.head; order != nil; order = order.next {
		stats.Size += order.RemainingQuantity
		stats.Count++
	}
	return stats
}

// PriceLevels is the price-level structure of one side of the book: price -> queue of the orders resting at that
// price, oldest first. Any ds.OrderedMap fits; the book is built with one per side (see NewBook).
type PriceLevels = ds.OrderedMap[int64, *PriceLevel]

// bookSide is one side of the book: its price levels and which end of them is the best price (the lowest ask, the
// highest bid). It lets the matching code be the same for both sides.
//
// The side caches its best level, so reading it never calls the structure. The book changes the structure only
// through put and delete, which keep the cache in step: a put compares the new price with the cached best, and only
// deleting the best level asks the structure (Min or Max) for the next one.
type bookSide struct {
	levels    PriceLevels
	bestIsMax bool
	bestPrice int64
	bestLevel *PriceLevel // nil when the side is empty
}

// best returns the price and the level of the side's best price level; false if the side is empty.
func (s *bookSide) best() (int64, *PriceLevel, bool) {
	return s.bestPrice, s.bestLevel, s.bestLevel != nil
}

// get returns the level at price; false if there is none.
func (s *bookSide) get(price int64) (*PriceLevel, bool) {
	return s.levels.Get(price)
}

// put stores level at price. If the price is at least as good as the cached best (or the side was empty), the level
// becomes the best.
func (s *bookSide) put(price int64, level *PriceLevel) {
	s.levels.Put(price, level)
	if s.bestLevel == nil || price == s.bestPrice || s.isBetter(price, s.bestPrice) {
		s.bestPrice, s.bestLevel = price, level
	}
}

// delete removes the level at price; false if there was none. Deleting the best level is the only case that asks the
// structure for the new best.
func (s *bookSide) delete(price int64) bool {
	if !s.levels.Delete(price) {
		return false
	}
	if price == s.bestPrice {
		s.refreshBest()
	}
	return true
}

// refreshBest reads the best level from the structure: Max for bids, Min for asks.
func (s *bookSide) refreshBest() {
	var ok bool
	if s.bestIsMax {
		s.bestPrice, s.bestLevel, ok = s.levels.Max()
	} else {
		s.bestPrice, s.bestLevel, ok = s.levels.Min()
	}
	if !ok {
		s.bestPrice, s.bestLevel = 0, nil
	}
}

// isBetter reports whether price is better than other on this side: higher for bids, lower for asks.
func (s *bookSide) isBetter(price, other int64) bool {
	if s.bestIsMax {
		return price > other
	}
	return price < other
}
