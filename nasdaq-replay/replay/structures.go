package replay

import (
	"fmt"
	"strings"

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

	// The Nasdaq price grid, in 1/10,000 USD, the same for every symbol. The array covers all of it.
	// Reg NMS (Rule 612): orders priced from $1 up are in whole cents, orders below $1 may use $0.0001 steps, so
	// minPrice ($0.0001) is the lowest price on the grid. maxPrice ($199,999.99) is the highest price Nasdaq order
	// entry accepts (OUCH 5.0 specification, "maximum price currently supported").
	minPrice  = 1
	oneDollar = 10_000
	centTick  = 100
	maxPrice  = 1_999_999_900
)

// Structure is a price-level structure the book can be built on. Initializer creates an empty instance for one side
// of a book: bestIsMax is true for the bid side.
type Structure struct {
	Name        string
	Initializer func(bestIsMax bool) orderbook.PriceLevels
}

// NewBook creates an empty book on structure s.
func (s Structure) NewBook() *orderbook.Book {
	return orderbook.NewBook(entity.Pair{}, s.Initializer(false), s.Initializer(true))
}

// StructureByName returns the structure with the given name from Structures; the error lists the available ones.
func StructureByName(name string) (Structure, error) {
	structures := Structures()
	names := make([]string, len(structures))
	for i, s := range structures {
		if s.Name == name {
			return s, nil
		}
		names[i] = s.Name
	}
	return Structure{}, fmt.Errorf("no structure %q (have: %s)", name, strings.Join(names, ", "))
}

// Structures lists every price-level structure, google/btree (the one the app uses) first.
func Structures() []Structure {
	return []Structure{
		{Name: "google/btree", Initializer: func(bool) orderbook.PriceLevels {
			return googlebtree.New[int64, *orderbook.PriceLevel](bookDegree)
		}},
		{Name: "btree", Initializer: func(bool) orderbook.PriceLevels {
			return btree.New[int64, *orderbook.PriceLevel](bookDegree)
		}},
		{Name: "rbtree", Initializer: func(bool) orderbook.PriceLevels {
			return rbtree.New[int64, *orderbook.PriceLevel]()
		}},
		{Name: "avltree", Initializer: func(bool) orderbook.PriceLevels {
			return avltree.New[int64, *orderbook.PriceLevel]()
		}},
		// The best price sits at the head of the list: ascending for asks, descending for bids.
		{Name: "skiplist", Initializer: func(bestIsMax bool) orderbook.PriceLevels {
			return skiplist.New[int64, *orderbook.PriceLevel](skipListMaxLevel, skipListSeed, !bestIsMax)
		}},
		// The whole Nasdaq grid for every symbol: no range is known in advance. A price off the grid (from $1 up but
		// not in whole cents) makes Put panic.
		{Name: "array", Initializer: func(bool) orderbook.PriceLevels {
			return array.New[*orderbook.PriceLevel](
				array.Segment{MinKey: minPrice, MaxKey: oneDollar - 1, Tick: 1},
				array.Segment{MinKey: oneDollar, MaxKey: maxPrice, Tick: centTick},
			)
		}},
	}
}
