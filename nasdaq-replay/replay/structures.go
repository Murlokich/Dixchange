package replay

import (
	"fmt"
	"strings"

	"github.com/Murlokich/Dixchange/ds/array"
	"github.com/Murlokich/Dixchange/ds/avltree"
	"github.com/Murlokich/Dixchange/ds/btree"
	"github.com/Murlokich/Dixchange/ds/rbtree"
	"github.com/Murlokich/Dixchange/ds/skiplist"
	"github.com/Murlokich/Dixchange/internal/domain/entity"
	orderbook "github.com/Murlokich/Dixchange/internal/matching_engine/order_book"
)

const (
	// bookDegree is the degree of the B-tree (ds/btree), the config default.
	bookDegree = 8

	// skipListLevelOdds sets the skip list's p = 1/4: each tower grows by one more level with that probability.
	// skipListSeed makes the tower heights reproducible. The cap on the towers is derived from the odds, see
	// skipListMaxLevel.
	skipListLevelOdds = 4
	skipListSeed      = 1

	// skipListMaxLevels is the number of price levels on one side the skip list's height cap is sized for, 2^16:
	// well above the ~11,600 distinct prices AMZN, the widest symbol, uses over the whole day.
	skipListMaxLevels = 1 << 16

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

// StructureByName returns the structure with the given name from Structures or TuningStructures; the error lists the
// available ones.
func StructureByName(name string) (Structure, error) {
	structures := append(Structures(), TuningStructures()...)
	names := make([]string, len(structures))
	for i, s := range structures {
		if s.Name == name {
			return s, nil
		}
		names[i] = s.Name
	}
	return Structure{}, fmt.Errorf("no structure %q (have: %s)", name, strings.Join(names, ", "))
}

// The parameter grid of TuningStructures.
var (
	tuningBTreeDegrees      = []int{2, 4, 8, 16, 32, 64, 128}
	tuningSkipListLevelOdds = []int{2, 4, 8} // p = 1/2, 1/4, 1/8
)

// TuningStructures lists one variant of each structure that has a parameter per value of its grid, named
// <structure>/<parameter>=<value>, e.g. btree/degree=16. They are for choosing the parameters (on the tuning symbol),
// not for the benchmark. The skip list's height cap is not tuned: it follows from the odds (skipListMaxLevel).
func TuningStructures() []Structure {
	structures := make([]Structure, 0, len(tuningBTreeDegrees)+len(tuningSkipListLevelOdds))
	for _, degree := range tuningBTreeDegrees {
		structures = append(structures, Structure{
			Name:        fmt.Sprintf("btree/degree=%d", degree),
			Initializer: bTree(degree),
		})
	}
	for _, odds := range tuningSkipListLevelOdds {
		structures = append(structures, Structure{
			Name:        fmt.Sprintf("skiplist/odds=%d", odds),
			Initializer: skipList(odds),
		})
	}
	return structures
}

// bTree returns the initializer of a B-tree side with the given degree.
func bTree(degree int) func(bool) orderbook.PriceLevels {
	return func(bool) orderbook.PriceLevels {
		return btree.New[int64, *orderbook.PriceLevel](degree)
	}
}

// skipList returns the initializer of a skip list side with p = 1/levelOdds and the height cap that follows from it.
// The best price sits at the head of the list: ascending for asks, descending for bids.
func skipList(levelOdds int) func(bool) orderbook.PriceLevels {
	maxLevel := skipListMaxLevel(levelOdds)
	return func(bestIsMax bool) orderbook.PriceLevels {
		return skiplist.New[int64, *orderbook.PriceLevel](maxLevel, levelOdds, skipListSeed, !bestIsMax)
	}
}

// skipListMaxLevel returns the skip list's height cap for p = 1/levelOdds: the smallest L with levelOdds^L >=
// skipListMaxLevels, i.e. log base levelOdds of the number of levels rounded up (Pugh, 1990: the height at which the
// top level holds about one node). Lower, the top level holds many nodes that every search walks along; higher only
// makes the head's tower and the search's predecessor array a few pointers longer. 2 -> 16, 4 -> 8, 8 -> 6.
func skipListMaxLevel(levelOdds int) int {
	level := 0
	for reach := 1; reach < skipListMaxLevels; reach *= levelOdds {
		level++
	}
	return level
}

// Structures lists every price-level structure that is benchmarked. google/btree (ds/googlebtree, the one the app
// uses) is not one of them: it is only the reference for the correctness tests of the others.
func Structures() []Structure {
	return []Structure{
		{Name: "btree", Initializer: bTree(bookDegree)},
		{Name: "rbtree", Initializer: func(bool) orderbook.PriceLevels {
			return rbtree.New[int64, *orderbook.PriceLevel]()
		}},
		{Name: "avltree", Initializer: func(bool) orderbook.PriceLevels {
			return avltree.New[int64, *orderbook.PriceLevel]()
		}},
		{Name: "skiplist", Initializer: skipList(skipListLevelOdds)},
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
