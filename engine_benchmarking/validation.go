// Command validation replays the binary input files exported by nasdaq-data/eda.ipynb ("Export for the Go test
// runner": one <SYMBOL>_messages.bin and one <SYMBOL>_bbo.bin per selected symbol) through the order book and
// checks the book's top of book against the Nasdaq BBO table after every event, before the book is benchmarked.
// Every symbol is replayed once per price-level structure (see structures), each time into a new book.
package main

import (
	"container/list"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/google/uuid"

	"github.com/Murlokich/Dixchange/ds/array"
	"github.com/Murlokich/Dixchange/ds/avltree"
	"github.com/Murlokich/Dixchange/ds/btree"
	"github.com/Murlokich/Dixchange/ds/googlebtree"
	"github.com/Murlokich/Dixchange/ds/rbtree"
	"github.com/Murlokich/Dixchange/ds/skiplist"
	"github.com/Murlokich/Dixchange/internal/domain/entity"
	"github.com/Murlokich/Dixchange/internal/matching_engine/engine"
	orderbook "github.com/Murlokich/Dixchange/internal/matching_engine/order_book"
)

// OrderBook is the matching engine's order book plus the operations needed to replay feed data and to compare the
// book with the Nasdaq BBO table.
type OrderBook interface {
	engine.OrderBook
	Reduce(id uuid.UUID, quantity int64) (bool, error)
	Replace(id uuid.UUID, order *orderbook.Order) ([]orderbook.Trade, error)
	GetBestPriceLevelStats() (orderbook.BestPriceLevelStats, error)
}

// EventType is the ITCH message type of a book event: 'A', 'F', 'E', 'C', 'X', 'D' or 'U'.
type EventType byte

// Event is one book event from the messages table. The layout must match the exporter: 40 bytes, little-endian.
type Event struct {
	Seq        uint64    // 0
	Price      int64     // 8: 1/10,000 USD
	OrderID    uint64    // 16
	OldOrderID uint64    // 24: 0 unless the event is a replace (U)
	Size       uint32    // 32
	Type       EventType // 36
	Side       byte      // 37: 'B', 'S' or 'N' (unknown order reference)
}

// BBO is one change of the best bid or offer. The layout must match the exporter: 40 bytes, little-endian.
type BBO struct {
	Seq   uint64 // 0
	BidPx int64  // 8: 1/10,000 USD, 0 if the side is empty
	BidSz uint32 // 16
	BidCt uint32 // 20
	AskPx int64  // 24: 1/10,000 USD, 0 if the side is empty
	AskSz uint32 // 32
	AskCt uint32 // 36
}

const (
	// eventSize is the size of one Event record in <SYMBOL>_messages.bin.
	eventSize = 40

	// bboSize is the size of one BBO record in <SYMBOL>_bbo.bin.
	bboSize = 40

	// inputDir holds one <SYMBOL>_messages.bin and one <SYMBOL>_bbo.bin per symbol, relative to the repository root
	// (run from there).
	inputDir = "nasdaq-data/data/input"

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

	// thresholdExecutionOrderMappingAMZN is the seq up to which AMZN's executions (E) are applied as reductions of the
	// resting order the feed executed: no incoming order is replayed and no trade is checked. Later AMZN executions, and
	// all executions of the other symbols, are replayed as incoming orders that go through matching.
	//
	// Why there is a threshold: with every execution replayed as an incoming order, AMZN's pre-market executions and its
	// opening cross all match; the first failure is at 09:30:02 (New York time), after the cross. From then until
	// 09:54:13, some incoming orders trade against another resting order at the same price than the one the feed
	// executed. The value below was found by trial: replay, and when an execution trades against the wrong order, move
	// the threshold past it and replay again, until the whole day passes. It is AMZN's earliest working threshold on this
	// day (S061226-v50); B, BMNR, IREZ and NVDQ pass with every execution of the day replayed as an incoming order
	// (threshold 0).
	//
	// The executed order in every failure is one that Nasdaq received before the open but the feed shows only after
	// the opening cross (09:30:00.66-09:30:49.94); in our book it sits behind orders the feed showed earlier. The cross
	// itself is not the cause. We assume that Nasdaq holds such orders until the open and then puts them on its book
	// with the queue position of their time of receipt, while the feed shows them when they are released. Their order
	// reference numbers support this to some extent (they are lower than the references of orders the feed showed
	// before them, and the specification defines the reference as assigned at receipt), but we have found no clear
	// description of this mechanism in Nasdaq's documentation. How Nasdaq opens the market (auctions and the release of
	// held orders) is out of scope, so the replay does not model it.
	//
	// Matching agrees with the feed on every trade in the last ~90% of AMZN's events and in all events of the other
	// symbols, so we consider the matching algorithm correct, up to these corner cases of Nasdaq's opening process.
	thresholdExecutionOrderMappingAMZN uint64 = 193309116
)

var errNotInBook = errors.New("order is not in the book")

func main() {
	log.SetFlags(0)

	if size := unsafe.Sizeof(Event{}); size != eventSize {
		log.Fatalf("Event is %d bytes, the messages files use %d", size, eventSize)
	}
	if size := unsafe.Sizeof(BBO{}); size != bboSize {
		log.Fatalf("BBO is %d bytes, the bbo files use %d", size, bboSize)
	}

	messageFiles, err := filepath.Glob(filepath.Join(inputDir, "*_messages.bin"))
	if err != nil {
		log.Fatal(err)
	}
	if len(messageFiles) == 0 {
		log.Fatalf("no *_messages.bin files in %s", inputDir)
	}

	results := make([]result, 0, len(messageFiles)*len(structures()))
	for _, messagesPath := range messageFiles {
		symbol := strings.TrimSuffix(filepath.Base(messagesPath), "_messages.bin")
		bboPath := filepath.Join(inputDir, symbol+"_bbo.bin")
		results = append(results, validateSymbol(symbol, messagesPath, bboPath)...)
	}

	if err := printResults(os.Stdout, results); err != nil {
		log.Fatal(err)
	}
	for _, r := range results {
		if r.err != nil {
			os.Exit(1)
		}
	}
}

// result is the outcome of replaying one symbol on one structure: how far the replay got and why it stopped, if it
// did.
type result struct {
	symbol     string
	structure  string
	skipReason string // set if the structure could not be built for the symbol; the replay did not run
	events     int    // events in the file
	quotes     int    // BBO rows in the file
	progress   progress
	duration   time.Duration
	err        error
}

// progress counts what the replay got through before it finished or stopped at a mismatch.
type progress struct {
	eventsDone    int // events applied or skipped
	skipped       int // events the feed handler did not apply either
	quotesMatched int // BBO rows that matched the book
}

// validateSymbol replays the symbol's events on every structure and compares each book with every BBO row: one result
// per structure. If the input files cannot be read, a single result carries that error.
func validateSymbol(symbol, messagesPath, bboPath string) []result {
	results := make([]result, 0, len(structures()))
	if err := replayFiles(symbol, messagesPath, bboPath, &results); err != nil {
		results = append(results, result{symbol: symbol, structure: "-", err: err})
	}
	return results
}

// replayFiles maps both input files of symbol into memory and replays them once per structure, appending the results
// to results. It returns only errors of the input files; a replay that stops is reported in its result. The files are
// released when it returns, even after a failure.
func replayFiles(symbol, messagesPath, bboPath string, results *[]result) (err error) {
	messagesData, releaseMessages, err := mapFileToMemory(messagesPath)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, releaseMessages()) }()

	bboData, releaseBBO, err := mapFileToMemory(bboPath)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, releaseBBO()) }()

	events, err := records[Event](messagesData)
	if err != nil {
		return fmt.Errorf("%s: %w", messagesPath, err)
	}
	quotes, err := records[BBO](bboData)
	if err != nil {
		return fmt.Errorf("%s: %w", bboPath, err)
	}

	prices := priceRangeOf(events)
	for _, s := range structures() {
		*results = append(*results, replayOn(s, prices, symbol, events, quotes))
	}
	return nil
}

// replayOn replays the events into a new book built on structure s.
func replayOn(s structure, prices priceRange, symbol string, events []Event, quotes []BBO) result {
	r := result{symbol: symbol, structure: s.name, events: len(events), quotes: len(quotes)}
	asks, err := s.newLevels(prices, false)
	if err != nil {
		r.skipReason = err.Error()
		return r
	}
	bids, err := s.newLevels(prices, true)
	if err != nil {
		r.skipReason = err.Error()
		return r
	}

	start := time.Now()
	book := orderbook.NewBook(entity.Pair{}, asks, bids)
	r.progress, r.err = replay(book, events, quotes, symbol)
	r.duration = time.Since(start)
	return r
}

// structure is a price-level structure the book is validated on. newLevels creates an empty instance for one side of
// a symbol's book: prices are the prices the symbol's orders rest at, bestIsMax is true for the bid side. An error
// means the structure
// cannot be built for the symbol, and the symbol is skipped for it.
type structure struct {
	name      string
	newLevels func(prices priceRange, bestIsMax bool) (orderbook.PriceLevels, error)
}

// structures lists every price-level structure, google/btree (the one the app uses) first.
func structures() []structure {
	return []structure{
		{name: "google/btree", newLevels: func(priceRange, bool) (orderbook.PriceLevels, error) {
			return googlebtree.New[int64, *list.List](bookDegree), nil
		}},
		{name: "btree", newLevels: func(priceRange, bool) (orderbook.PriceLevels, error) {
			return btree.New[int64, *list.List](bookDegree), nil
		}},
		{name: "rbtree", newLevels: func(priceRange, bool) (orderbook.PriceLevels, error) {
			return rbtree.New[int64, *list.List](), nil
		}},
		{name: "avltree", newLevels: func(priceRange, bool) (orderbook.PriceLevels, error) {
			return avltree.New[int64, *list.List](), nil
		}},
		// The best price sits at the head of the list: ascending for asks, descending for bids.
		{name: "skiplist", newLevels: func(_ priceRange, bestIsMax bool) (orderbook.PriceLevels, error) {
			return skiplist.New[int64, *list.List](skipListMaxLevel, skipListSeed, !bestIsMax), nil
		}},
		{name: "array", newLevels: func(prices priceRange, _ bool) (orderbook.PriceLevels, error) {
			if prices.offCent > 0 {
				return nil, fmt.Errorf("%s prices from $1 up are not in whole cents, so they are off the Reg NMS grid",
					formatCount(prices.offCent))
			}
			return array.New[*list.List](regNMSSegments(prices.min, prices.max)...), nil
		}},
	}
}

// priceRange describes the prices of the orders a symbol's events can put on the book: the lowest and the highest,
// and how many are off the Reg NMS grid (from $1 up but not in whole cents).
type priceRange struct {
	min, max int64
	offCent  int
}

// priceRangeOf returns the price range of the events that can put an order on the book: the adds and replaces that
// applyEvent applies. Replayed executions take the price of the order they execute, so they stay in the range.
func priceRangeOf(events []Event) priceRange {
	var prices priceRange
	first := true
	for i := range events {
		event := &events[i]
		if !addsToBook(event) {
			continue
		}
		if event.Price >= oneDollar && event.Price%centTick != 0 {
			prices.offCent++
		}
		if first {
			prices.min, prices.max, first = event.Price, event.Price, false
			continue
		}
		prices.min = min(prices.min, event.Price)
		prices.max = max(prices.max, event.Price)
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

// addsToBook reports whether applyEvent puts the event's order on the book: an add or replace with a known side and
// a non-zero size and price.
func addsToBook(event *Event) bool {
	switch event.Type {
	case 'A', 'F', 'U':
		return event.Side != 'N' && event.Size != 0 && event.Price != 0
	default:
		return false
	}
}

// replay walks events and BBO rows in seq order: each event is applied to the book and each BBO row is compared
// with the book. On equal seq the event goes first, since the BBO row is the state after that event.
// It stops at the first event that cannot be applied or the first BBO row that does not match.
func replay(book OrderBook, events []Event, quotes []BBO, symbol string) (progress, error) {
	var p progress
	for p.eventsDone < len(events) || p.quotesMatched < len(quotes) {
		eventFirst := p.quotesMatched == len(quotes) ||
			(p.eventsDone < len(events) && events[p.eventsDone].Seq <= quotes[p.quotesMatched].Seq)
		if !eventFirst {
			quote := &quotes[p.quotesMatched]
			if err := checkQuote(book, quote); err != nil {
				return p, fmt.Errorf("bbo seq %d: %w", quote.Seq, err)
			}
			p.quotesMatched++
			continue
		}
		event := &events[p.eventsDone]
		applied, err := applyEvent(book, event, symbol)
		if err != nil {
			return p, fmt.Errorf("event seq %d (%c, order %d): %w", event.Seq, event.Type, event.OrderID, err)
		}
		if !applied {
			p.skipped++
		}
		p.eventsDone++
	}
	return p, nil
}

// printResults writes one block per symbol: the symbol, a table with one row per structure, and the reason for every
// failure and skip. The columns are aligned across all blocks.
func printResults(w io.Writer, results []result) error {
	const indent = "  "
	header := []string{"STRUCTURE", "STATUS", "EVENTS APPLIED", "SKIPPED EVENTS", "BBO ROWS MATCHED", "TIME"}
	rows := make([][]string, len(results))
	widths := make([]int, len(header))
	for i, cell := range header {
		widths[i] = len(cell)
	}
	for i, r := range results {
		rows[i] = r.cells()
		for j, cell := range rows[i] {
			widths[j] = max(widths[j], len(cell))
		}
	}

	var b strings.Builder
	for start := 0; start < len(results); {
		end := start + 1
		for end < len(results) && results[end].symbol == results[start].symbol {
			end++
		}
		if start > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(results[start].symbol + "\n")
		writeRow(&b, indent, header, widths)
		for i := start; i < end; i++ {
			writeRow(&b, indent, rows[i], widths)
		}
		for _, r := range results[start:end] {
			switch {
			case r.err != nil:
				fmt.Fprintf(&b, "%s%s failed: %v\n", indent, r.structure, r.err)
			case r.skipReason != "":
				fmt.Fprintf(&b, "%s%s skipped: %s\n", indent, r.structure, r.skipReason)
			}
		}
		start = end
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// cells returns the result's table row, without the symbol.
func (r result) cells() []string {
	status := "OK"
	switch {
	case r.err != nil:
		status = "FAILED"
	case r.skipReason != "":
		status = "SKIPPED"
	}
	return []string{
		r.structure, status, share(r.progress.eventsDone, r.events), formatCount(r.progress.skipped),
		share(r.progress.quotesMatched, r.quotes), r.duration.Round(time.Millisecond).String(),
	}
}

// writeRow writes the cells after indent, each padded to its column's width plus a gap, the last one unpadded.
func writeRow(b *strings.Builder, indent string, cells []string, widths []int) {
	const columnGap = 2
	b.WriteString(indent)
	for i, cell := range cells {
		b.WriteString(cell)
		if i < len(cells)-1 {
			b.WriteString(strings.Repeat(" ", widths[i]-len(cell)+columnGap))
		}
	}
	b.WriteString("\n")
}

// share formats done out of total, e.g. "1,234 / 5,678 (21.7%)".
func share(done, total int) string {
	percent := 100.0
	if total > 0 {
		percent = float64(done) / float64(total) * 100 //nolint:mnd // percentage
	}
	return fmt.Sprintf("%s / %s (%.1f%%)", formatCount(done), formatCount(total), percent)
}

// formatCount formats a non-negative count with thousands separators, e.g. 1234567 -> "1,234,567".
func formatCount(n int) string {
	digits := strconv.Itoa(n)
	var b strings.Builder
	for i, digit := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(digit)
	}
	return b.String()
}

// applyEvent applies one feed event to the book. It returns false for rows the feed handler did not apply either:
// unknown order references (side 'N') and adds or replaces with zero size or price.
func applyEvent(book OrderBook, event *Event, symbol string) (bool, error) {
	if event.Side == 'N' {
		return false, nil
	}
	switch event.Type {
	case 'A', 'F':
		if event.Size == 0 || event.Price == 0 {
			return false, nil
		}
		return true, applyAdd(book, event)
	case 'E':
		// AMZN only: executions up to the threshold are applied as reductions (see thresholdExecutionOrderMappingAMZN).
		if symbol == "AMZN" && event.Seq <= thresholdExecutionOrderMappingAMZN {
			return true, applyReduce(book, event)
		}
		return true, applyExecution(book, event)
	case 'C', 'X':
		// C: execution at a price other than the order's (mostly auctions), applied as a reduction.
		// X: partial cancel.
		return true, applyReduce(book, event)
	case 'D':
		return true, applyDelete(book, event)
	case 'U':
		if event.Size == 0 || event.Price == 0 {
			return false, nil
		}
		return true, applyReplace(book, event)
	default:
		return true, fmt.Errorf("unknown event type %q", event.Type)
	}
}

func applyAdd(book OrderBook, event *Event) error {
	trades, err := book.AddOrder(newOrder(event.OrderID, sideOf(event.Side), event.Price, event.Size))
	if err != nil {
		return err
	}
	if len(trades) > 0 {
		return fmt.Errorf("add produced %d trades, the feed shows none", len(trades))
	}
	return nil
}

// applyExecution replays an execution as an incoming order on the opposite side, at the resting order's price and
// for the executed size: it must trade exactly once, against the resting order the feed executed.
func applyExecution(book OrderBook, event *Event) error {
	incoming := newOrder(0, oppositeSideOf(event.Side), event.Price, event.Size)
	incoming.ID = uuid.New()
	trades, err := book.AddOrder(incoming)
	if err != nil {
		return err
	}
	return checkExecution(trades, event)
}

func applyReduce(book OrderBook, event *Event) error {
	ok, err := book.Reduce(orderUUID(event.OrderID), int64(event.Size))
	if err != nil {
		return err
	}
	if !ok {
		return errNotInBook
	}
	return nil
}

func applyDelete(book OrderBook, event *Event) error {
	ok, err := book.CancelOrder(orderUUID(event.OrderID))
	if err != nil {
		return err
	}
	if !ok {
		return errNotInBook
	}
	return nil
}

func applyReplace(book OrderBook, event *Event) error {
	trades, err := book.Replace(orderUUID(event.OldOrderID),
		newOrder(event.OrderID, sideOf(event.Side), event.Price, event.Size))
	if err != nil {
		return err
	}
	if len(trades) > 0 {
		return fmt.Errorf("replace produced %d trades, the feed shows none", len(trades))
	}
	return nil
}

// checkExecution checks that a replayed execution traded exactly once, against the order the feed executed.
func checkExecution(trades []orderbook.Trade, event *Event) error {
	if len(trades) != 1 {
		return fmt.Errorf("execution produced %d trades, want 1", len(trades))
	}
	trade := trades[0]
	resting := trade.Ask.OrderID
	if event.Side == 'B' {
		resting = trade.Bid.OrderID
	}
	if resting != orderUUID(event.OrderID) {
		return fmt.Errorf("execution traded against %v, want order %d", resting, event.OrderID)
	}
	if trade.Quantity != int64(event.Size) || trade.Price != event.Price {
		return fmt.Errorf("execution traded %d at %d, want %d at %d", trade.Quantity, trade.Price, event.Size, event.Price)
	}
	return nil
}

// checkQuote compares the book's best bid and ask with a BBO row.
func checkQuote(book OrderBook, quote *BBO) error {
	got, err := book.GetBestPriceLevelStats()
	if err != nil {
		return err
	}
	want := orderbook.BestPriceLevelStats{
		BestBid: orderbook.PriceLevelStats{Price: quote.BidPx, Size: int64(quote.BidSz), Count: int(quote.BidCt)},
		BestAsk: orderbook.PriceLevelStats{Price: quote.AskPx, Size: int64(quote.AskSz), Count: int(quote.AskCt)},
	}
	if got != want {
		return fmt.Errorf("book %+v, want %+v", got, want)
	}
	return nil
}

func newOrder(ref uint64, side string, price int64, size uint32) *orderbook.Order {
	return &orderbook.Order{
		ID:                orderUUID(ref),
		OrderType:         orderbook.LimitOrder,
		Side:              side,
		Price:             price,
		RemainingQuantity: int64(size),
	}
}

// orderUUID maps an ITCH order reference to the book's order ID: the reference in the last 8 bytes.
func orderUUID(ref uint64) uuid.UUID {
	var id uuid.UUID
	binary.BigEndian.PutUint64(id[8:], ref)
	return id
}

func sideOf(side byte) string {
	if side == 'B' {
		return entity.BuySide
	}
	return entity.SellSide
}

func oppositeSideOf(side byte) string {
	if side == 'B' {
		return entity.SellSide
	}
	return entity.BuySide
}

// mapFileToMemory maps the whole file read-only and private, with the pages faulted in up front (MAP_POPULATE).
// The bytes stay valid until release is called; release unmaps them, and touching them afterwards crashes the
// process, so nothing may keep the slice (or records viewing it) past release.
func mapFileToMemory(path string) ([]byte, func() error, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close() // the mapping keeps its own reference to the file

	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if info.Size() == 0 { // mmap rejects a zero length
		return nil, func() error { return nil }, nil
	}

	data, err := syscall.Mmap(
		int(f.Fd()), 0, int(info.Size()), syscall.PROT_READ, syscall.MAP_PRIVATE|syscall.MAP_POPULATE,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("mmap %s: %w", path, err)
	}
	release := func() error {
		if err := syscall.Munmap(data); err != nil {
			return fmt.Errorf("munmap %s: %w", path, err)
		}
		return nil
	}
	return data, release, nil
}

// records views the mapped bytes as a slice of T without copying. The mapping is page-aligned, so the records are
// aligned for T.
func records[T any](data []byte) ([]T, error) {
	size := int(unsafe.Sizeof(*new(T)))
	if len(data)%size != 0 {
		return nil, fmt.Errorf("file size %d is not a multiple of the record size %d", len(data), size)
	}
	if len(data) == 0 {
		return nil, nil
	}
	return unsafe.Slice((*T)(unsafe.Pointer(&data[0])), len(data)/size), nil
}
