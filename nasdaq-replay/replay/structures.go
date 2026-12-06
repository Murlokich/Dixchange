package replay

import (
	"fmt"

	"github.com/Murlokich/Dixchange/ds/array"
	"github.com/Murlokich/Dixchange/ds/avltree"
	"github.com/Murlokich/Dixchange/ds/btree"
	"github.com/Murlokich/Dixchange/ds/googlebtree"
	"github.com/Murlokich/Dixchange/ds/rbtree"
	"github.com/Murlokich/Dixchange/ds/skiplist"
	"github.com/Murlokich/Dixchange/internal/domain/entity"
	orderbook "github.com/Murlokich/Dixchange/internal/matching_engine/order_book"
)

const (
	// bookDegree is the degree of both B-trees (google/btree and ds/btree), the config default.
	bookDegree = 8

	// skipListMaxLevel caps the skip list's towers: about log4 of the number of price levels on a side (AMZN has
	// ~11,600 distinct prices over the day, log4 of that is ~6.8). skipListSeed makes the tower heights reproducible.
	skipListMaxLevel = 8
	skipListSeed     = 1

	// oneDollar and centTick are in 1/10,000 USD. Reg NMS (Rule 612): orders priced from $1 up are in whole cents,
	// orders below $1 may use $0.0001 steps. The array's segments follow this grid.
	oneDollar = 10_000
	centTick  = 100
)

// Structure is a price-level structure the book can be built on. NewLevels creates an empty instance for one side of
// a symbol's book: prices are the prices the symbol's orders rest at, bestIsMax is true for the bid side. An error
// means the structure cannot be built for the symbol.
type Structure struct {
	Name      string
	NewLevels func(prices PriceRange, bestIsMax bool) (orderbook.PriceLevels, error)
}

// NewBook creates an empty book on structure s, for a symbol whose orders rest at prices.
func (s Structure) NewBook(prices PriceRange) (*orderbook.Book, error) {
	asks, err := s.NewLevels(prices, false)
	if err != nil {
		return nil, err
	}
	bids, err := s.NewLevels(prices, true)
	if err != nil {
		return nil, err
	}
	return orderbook.NewBook(entity.Pair{}, asks, bids), nil
}

// Structures lists every price-level structure, google/btree (the one the app uses) first.
func Structures() []Structure {
	return []Structure{
		{Name: "google/btree", NewLevels: func(PriceRange, bool) (orderbook.PriceLevels, error) {
			return googlebtree.New[int64, *orderbook.PriceLevel](bookDegree), nil
		}},
		{Name: "btree", NewLevels: func(PriceRange, bool) (orderbook.PriceLevels, error) {
			return btree.New[int64, *orderbook.PriceLevel](bookDegree), nil
		}},
		{Name: "rbtree", NewLevels: func(PriceRange, bool) (orderbook.PriceLevels, error) {
			return rbtree.New[int64, *orderbook.PriceLevel](), nil
		}},
		{Name: "avltree", NewLevels: func(PriceRange, bool) (orderbook.PriceLevels, error) {
			return avltree.New[int64, *orderbook.PriceLevel](), nil
		}},
		// The best price sits at the head of the list: ascending for asks, descending for bids.
		{Name: "skiplist", NewLevels: func(_ PriceRange, bestIsMax bool) (orderbook.PriceLevels, error) {
			return skiplist.New[int64, *orderbook.PriceLevel](skipListMaxLevel, skipListSeed, !bestIsMax), nil
		}},
		{Name: "array", NewLevels: func(prices PriceRange, _ bool) (orderbook.PriceLevels, error) {
			if prices.OffCent > 0 {
				return nil, fmt.Errorf("%d prices from $1 up are not in whole cents, so they are off the Reg NMS grid",
					prices.OffCent)
			}
			return array.New[*orderbook.PriceLevel](regNMSSegments(prices.Min, prices.Max)...), nil
		}},
	}
}

// PriceRange describes the prices of the orders a symbol's events can put on the book: the lowest and the highest,
// and how many are off the Reg NMS grid (from $1 up but not in whole cents).
type PriceRange struct {
	Min, Max int64
	OffCent  int
}

// PriceRangeOf returns the price range of the events that can put an order on the book: the adds and replaces that
// Apply applies. Replayed executions take the price of the order they execute, so they stay in the range.
func PriceRangeOf(events []Event) PriceRange {
	var prices PriceRange
	first := true
	for i := range events {
		event := &events[i]
		if !addsToBook(event) {
			continue
		}
		if event.Price >= oneDollar && event.Price%centTick != 0 {
			prices.OffCent++
		}
		if first {
			prices.Min, prices.Max, first = event.Price, event.Price, false
			continue
		}
		prices.Min = min(prices.Min, event.Price)
		prices.Max = max(prices.Max, event.Price)
	}
	return prices
}

// regNMSSegments returns the Reg NMS price grid clipped to [minPrice, maxPrice]: $0.0001 steps below $1 and $0.01
// steps from $1 up, one segment each, leaving out a segment the range does not reach. Both prices must be on the grid.
func regNMSSegments(minPrice, maxPrice int64) []array.Segment {
	segments := make([]array.Segment, 0, 2) //nolint:mnd // at most the two segments of the grid
	if minPrice < oneDollar {
		segments = append(segments, array.Segment{MinKey: minPrice, MaxKey: min(maxPrice, oneDollar-1), Tick: 1})
	}
	if maxPrice >= oneDollar {
		segments = append(segments, array.Segment{MinKey: max(minPrice, oneDollar), MaxKey: maxPrice, Tick: centTick})
	}
	return segments
}

// addsToBook reports whether Apply puts the event's order on the book: an add or replace with a known side and
// a non-zero size and price.
func addsToBook(event *Event) bool {
	switch event.Type {
	case 'A', 'F', 'U':
		return event.Side != 'N' && event.Size != 0 && event.Price != 0
	default:
		return false
	}
}
