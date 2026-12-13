# Order book data structures: implementation ideas

Working notes for benchmarking the price-level structure of the order book. Ideas to be
implemented, benchmarked and compared, not decisions.

## Current state

- `ds/`: every structure implements `ds.OrderedMap[K, V]` (idea 1, generic K/V); the book uses
  them as `orderbook.PriceLevels` = `ds.OrderedMap[int64, *PriceLevel]`.
- `ds/googlebtree`: adapts `google/btree.BTreeG` to `ds.OrderedMap`, the library baseline.
  `BTreeG` compares through a func value: an indirect, non-inlinable call on every
  comparison. Note this cost when comparing it with the structures written here.
- `sides.go`: `PriceLevel`, `PriceLevels` and `bookSide` (`levels` + `bestIsMax` + the cached
  best level of idea 5), i.e. idea 3a below. `PriceLevel` is the level's FIFO queue as an intrusive doubly linked list
  (`head`, `tail`; each `Order` has `prev`, `next` and `level`), so a resting order is one
  allocation and the queue needs no type assertions. The price is the key, not a field. `NewBook(pair, asks, bids)` takes the two structures from the caller.

## Common to all ideas

- Key the structures by price (`int64`) with the order queue (`*PriceLevel`) as the value,
  instead of storing `PriceLevel` with a `less` func. Comparisons become native `<` on
  `int64`.
- Every structure provides the same operations: `Len`, `Get`, `Put`, `Delete`, `Min`, `Max`.

## Idea 1: K, V as generics

- Each structure is a generic ordered map `Map[K cmp.Ordered, V any]`, independent of the
  order book, instantiated as `Map[int64, *PriceLevel]`.
- Why it should be cheap: Go compiles generics per GC shape. `int64` is a value shape, so it
  gets its own compiled copy and `<` stays native. `*PriceLevel` falls into the shared pointer
  shape, but the structure only stores and returns it, never calls methods on it.
- Possible costs: the hidden dictionary argument, and the compiler being more conservative
  about inlining generic code.

## Idea 2: direct implementation

- The same structures with no type parameters, written for `int64` keys and `*PriceLevel`
  values only. The code is idea 1 with `K` and `V` substituted.
- Note: not fully generic-free either, since `slices.BinarySearch` / `Insert` / `Delete`
  are generic.
- Benchmark one structure (e.g. sorted array) in both versions. If they're within noise,
  use idea 1 for all structures and cite the check; if idea 2 clearly wins, write them all
  directly.

## Idea 3: side separation through an interface

How asks and bids pick their best price on top of a structure. The thing to measure is the
number of indirect calls per operation.

- **3a. Concrete side struct holding an `orderedMap` interface + `bestIsMax` flag.**
  No `bookSide` interface: `Book` holds `*bookSide`, `getBestPriceLevel` branches on the flag
  (fixed per side, so always predicted). One indirect call per operation (into the
  structure). Least code: a structure only implements `orderedMap`, no adapters. Loses the
  per-side layout choice (e.g. a sorted array wants the best price at the cheap end); that
  choice moves into the structure's constructor.
- **3b. Per-structure adapter pairs embedding the concrete type** (`btreeAsks`,
  `btreeBids`, `sortedArrayAsks`, ...) behind the `bookSide` interface. One indirect call
  (`bookSide`), the structure's methods can inline. About 10 lines of boilerplate per
  structure; each pair can choose its own layout per side.
- **3c. `asks` / `bids` structs embedding the `orderedMap` interface behind the `bookSide`
  interface.** Two indirect calls per operation (`bookSide`, then `orderedMap`; promoted
  methods are wrappers that dispatch again). Estimated ~1-2 ns per operation, constant across
  structures, but it shrinks relative gaps in microbenchmarks of cheap operations.

## Idea 4: price -> level hash map in front of the structure

- A `map[int64]*PriceLevel` from price to level queue, kept in the shared book code next to the
  structure. Finding an existing level is a map `Get` in O(1) and never descends the
  structure; the structure is touched only to create or remove a level and to find the best
  price.
- Today the book finds existing levels with the structure's `Get` (a descent for the trees and
  the skip list, O(1) for the array).
- Expected gain: adds to existing levels stop touching the structure, so the
  structure-touching share drops further (only level creation, removal and best-price moves).
- Expected costs: a map insert/delete on every level creation/removal, extra memory, rehash
  spikes when the map grows (tails), more GC work (map values are pointers).
- Fairness: every structure with the map or none in one comparison; run each structure both
  ways ("structure only" vs "map + structure"). The array already has O(1) `Get`, so the map
  should help it least, or cost it.
- Implemented (11 Dec 2026), not measured yet: `ds/hashindex` wraps any `ds.OrderedMap`
  (`Get` reads only the map; `Put`/`Delete` change both; `Min`/`Max`/`Len` are the
  structure's), so the book code is unchanged. In the replay each structure except the array
  (its `Get` is already an index; the `levelmap` set takes it plain) has a `+map` variant (`replay.LevelMapStructures`, `bench list levelmap`, `STRUCTURE_SET=levelmap`);
  all of them pass `make validate-replay`, and the `ds` tests and fuzzing cover the wrapper.
  Cost of the wrapper itself: one more indirect call on `Put`/`Delete`/`Min`/`Max`.

## Idea 5: cached best price level in the book (implemented 6 Dec 2026, always on)

- `bookSide` keeps its best level (`bestPrice` + `bestLevel`, nil when the side is empty) next to
  the structure. The book changes the structure only through `bookSide.put` / `delete`:
  a `put` at a price at least as good as the cached best (or into an empty side) becomes the
  best without asking the structure; a `delete` of the best price calls `Min`/`Max` for the next
  one, the only time the structure's `Min`/`Max` is called.
- `best()` reads the cached value and never calls the structure.
- Decided: always on, not a measured variant (enough other variants to benchmark). The
  validation replay checks the cache against every Nasdaq BBO row; `sides_test.go` checks it
  against the structure's own `Min`/`Max`.
- Why it matters: every `AddOrder` reads the opposite side's best price at least once, and every
  replayed execution reads it per level it trades at. That is 49-77% of events in calls on the
  real flow (see "Findings" below), nearly as many as `Get`.
- Also a fairness point: today rbtree and avltree (cached min/max node), the skip list
  (head/tail) and the array (`first`/`last`) answer `Min`/`Max` in O(1), while both B-trees
  descend to the leftmost/rightmost leaf on every call. A cache in the shared book code makes
  this the same for all structures; caching inside each structure instead would leave
  google/btree (library) without it.
- Costs: one comparison with the cached price on every `put` and `delete`, and a `Min`/`Max`
  call each time the best level is removed.
- Together with idea 4, the structure is touched only to create or remove a level and to find
  the next best price after the best level goes.

## Findings: structure calls on real flow (`cmd/analyze`, 5 Dec 2026)

Calls the book makes to its price-level structure, both sides, as a share of the measured
events (AMZN after its 10% point, the others the whole day). `Len` is not counted.

Before the cached best (5 Dec 2026; no price -> level map, no cached best):

| Symbol | Events | Get | Put | Delete | Best (Min/Max) | All calls |
|---|---|---|---|---|---|---|
| AMZN | 6,491,784 | 75.3% | 20.3% | 20.4% | 76.6% | 192.5% |
| BMNR | 757,693 | 51.8% | 2.5% | 2.5% | 54.1% | 110.9% |
| B | 1,077,287 | 70.2% | 32.5% | 32.5% | 71.7% | 206.9% |
| IREZ | 559,543 | 54.2% | 5.5% | 5.5% | 54.3% | 119.5% |
| NVDQ | 692,690 | 48.3% | 1.7% | 1.7% | 48.8% | 100.5% |

- `Get` is about the share of adds and replaces: each looks up its own level. `Best` is about the
  same plus the replayed executions: each `AddOrder` reads the opposite side's best price first,
  even when it doesn't cross.
- Level churn (`Put`, `Delete`) is much smaller: 1.7-5.5% of events for BMNR, IREZ and NVDQ,
  20% for AMZN, 32.5% for B. Put = Delete for the full-day symbols (the book starts and ends
  empty).
- So in today's book nearly every add touches the structure twice. With ideas 4 and 5 together,
  only level churn plus the next-best lookups would remain: Put + Delete is 3.4% (NVDQ) to 65%
  (B) of events in calls, plus one `Min`/`Max` for each removed level that was the best (not
  counted yet; at most the Delete share again).
With the cached best (idea 5, 6 Dec 2026; still no price -> level map). Get, Put and Delete are
unchanged; Best now counts only the `Min`/`Max` calls after the best level is deleted:

| Symbol | Get | Put | Delete | Best (Min/Max) | All calls | Best ÷ Delete |
|---|---|---|---|---|---|---|
| AMZN | 75.3% | 20.3% | 20.4% | 1.9% | 117.8% | 9.2% |
| BMNR | 51.8% | 2.5% | 2.5% | 2.1% | 58.9% | 84.3% |
| B | 70.2% | 32.5% | 32.5% | 3.4% | 138.6% | 10.5% |
| IREZ | 54.2% | 5.5% | 5.5% | 3.3% | 68.5% | 59.7% |
| NVDQ | 48.3% | 1.7% | 1.7% | 1.3% | 53.0% | 76.5% |

- Best ÷ Delete is the share of removed levels that were the best one. The wide, busy books
  (AMZN, B) churn mostly levels behind the best (~10%); the small and sparse ones (BMNR, NVDQ,
  IREZ) mostly the best level itself (60-84%).
- What idea 4 would still leave (Put + Delete + Best): 4.7% (NVDQ), 7.1% (BMNR), 14.3% (IREZ),
  42.6% (AMZN), 68.4% (B) of events in calls.
- An earlier per-quarter version of `cmd/analyze` showed the last quarter of the events with the
  fewest calls for every symbol, mostly less level churn (the tool now reports totals only).

## Variants to measure

Choices made for the first version of each structure in `ds/`, with the alternative to
benchmark against.

- **Skip list, tower allocation.** Now: the tower is a separate slice, so 2 allocations per
  node. Variant: a fixed `[maxLevel]*node` array inside the node, so 1 allocation but
  `maxLevel` pointers on every node.
- **Skip list, order of the bid side.** Now: the bid side is built descending (`asc = false`),
  so the best price sits at the cheap head end. Variant: ascending + tail pointer for both
  sides, to measure how much the head/tail asymmetry costs.
- **B-tree, search inside a node.** Now: linear scan (as Rust's `BTreeMap`; branch-predictable,
  streams through the keys). Variant: binary search (as `google/btree`). Expected to interact
  with the degree: linear should win for small nodes, binary for large ones.
- **B-tree, degree.** Sweep the minimum degree t = 2, 4, 8, 16, 32, 64. t = 2 is a 2-3-4 tree,
  equivalent to a red-black tree.

## How to measure

- `go test -bench -benchmem -count=N` + `benchstat` for time and allocs per op.
- `go build -gcflags=-m` to see what inlines and what escapes.
- Per-node heap objects (trees, skip lists) vs contiguous memory (sorted array) are expected
  to matter more than any of the dispatch questions above.
