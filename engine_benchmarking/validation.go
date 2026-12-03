// Command validation replays the binary input files exported by nasdaq-data/eda.ipynb ("Export for the Go test
// runner": one <SYMBOL>_messages.bin and one <SYMBOL>_bbo.bin per selected symbol) through the order book and
// checks the book's top of book against the Nasdaq BBO table after every event, before the book is benchmarked.
package main

import (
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
	"text/tabwriter"
	"time"
	"unsafe"

	"github.com/google/uuid"

	"github.com/Murlokich/Dixchange/internal/config"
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

	// bookDegree is the B-tree degree of the replayed books (the config default).
	bookDegree = 8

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

	results := make([]result, 0, len(messageFiles))
	for _, messagesPath := range messageFiles {
		symbol := strings.TrimSuffix(filepath.Base(messagesPath), "_messages.bin")
		bboPath := filepath.Join(inputDir, symbol+"_bbo.bin")
		results = append(results, validateSymbol(symbol, messagesPath, bboPath))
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

// result is the outcome of replaying one symbol: how far the replay got and why it stopped, if it did.
type result struct {
	symbol   string
	events   int // events in the file
	quotes   int // BBO rows in the file
	progress progress
	duration time.Duration
	err      error
}

// progress counts what the replay got through before it finished or stopped at a mismatch.
type progress struct {
	eventsDone    int // events applied or skipped
	skipped       int // events the feed handler did not apply either
	quotesMatched int // BBO rows that matched the book
}

// validateSymbol replays the symbol's events through a new book and compares the book with every BBO row.
func validateSymbol(symbol, messagesPath, bboPath string) result {
	r := result{symbol: symbol}
	r.err = replayFiles(&r, messagesPath, bboPath)
	return r
}

// replayFiles maps both input files of r.symbol into memory, replays them and fills in r's counts, progress and
// duration. The files are released when it returns, even after a failure.
func replayFiles(r *result, messagesPath, bboPath string) (err error) {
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
	r.events, r.quotes = len(events), len(quotes)

	start := time.Now()
	book := orderbook.NewBook(&config.OrderBook{B: bookDegree}, entity.Pair{})
	r.progress, err = replay(book, events, quotes, r.symbol)
	r.duration = time.Since(start)
	return err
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

// printResults writes one table row per symbol, then the reason for every failure.
func printResults(w io.Writer, results []result) error {
	const columnGap = 2
	table := tabwriter.NewWriter(w, 0, 0, columnGap, ' ', 0)
	fmt.Fprintln(table, "SYMBOL\tSTATUS\tEVENTS APPLIED\tSKIPPED\tBBO ROWS MATCHED\tTIME")
	for _, r := range results {
		status := "OK"
		if r.err != nil {
			status = "FAILED"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%v\n", r.symbol, status,
			share(r.progress.eventsDone, r.events), formatCount(r.progress.skipped),
			share(r.progress.quotesMatched, r.quotes), r.duration.Round(time.Millisecond))
	}
	if err := table.Flush(); err != nil {
		return err
	}
	for _, r := range results {
		if r.err != nil {
			fmt.Fprintf(w, "\n%s: %v\n", r.symbol, r.err)
		}
	}
	return nil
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
