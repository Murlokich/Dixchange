// Command validate replays the Nasdaq input files (see replay.InputDir) through the order book, once per price-level
// structure and each time into a new book, and checks the book against the feed after every event: the trades each
// operation must or must not produce, and the top of book against the Nasdaq BBO table. It is the correctness gate
// before the book is benchmarked. Run it from the repository root: make validate-replay.
package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Murlokich/Dixchange/engine_benchmarking/replay"
	orderbook "github.com/Murlokich/Dixchange/internal/matching_engine/order_book"
)

func main() {
	log.SetFlags(0)

	symbols, err := replay.Symbols()
	if err != nil {
		log.Fatal(err)
	}
	results := make([]result, 0, len(symbols)*len(replay.Structures()))
	for _, symbol := range symbols {
		results = append(results, validateSymbol(symbol)...)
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

// validateSymbol replays the symbol's events on every structure and checks each book against the feed: one result per
// structure. If the input files cannot be read or released, a result with structure "-" carries that error.
func validateSymbol(symbol replay.Symbol) []result {
	input, release, err := replay.Load(symbol)
	if err != nil {
		return []result{{symbol: symbol.Name, structure: "-", err: err}}
	}
	prices := replay.PriceRangeOf(input.Events)
	results := make([]result, 0, len(replay.Structures())+1)
	for _, s := range replay.Structures() {
		results = append(results, validateOn(s, prices, symbol.Name, input))
	}
	if err := release(); err != nil {
		results = append(results, result{symbol: symbol.Name, structure: "-", err: err})
	}
	return results
}

// validateOn replays the input into a new book built on structure s.
func validateOn(s replay.Structure, prices replay.PriceRange, symbol string, input replay.Input) result {
	r := result{symbol: symbol, structure: s.Name, events: len(input.Events), quotes: len(input.Quotes)}
	book, err := s.NewBook(prices)
	if err != nil {
		r.skipReason = err.Error()
		return r
	}
	start := time.Now()
	r.progress, r.err = run(book, input, symbol)
	r.duration = time.Since(start)
	return r
}

// run walks events and BBO rows in seq order: each event is applied to the book and its trades checked, and each BBO
// row is compared with the book. On equal seq the event goes first, since the BBO row is the state after that event.
// It stops at the first event that cannot be applied or checked, or the first BBO row that does not match.
func run(book replay.OrderBook, input replay.Input, symbol string) (progress, error) {
	events, quotes := input.Events, input.Quotes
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
		op, trades, err := replay.Apply(book, event, symbol)
		if err == nil {
			err = checkTrades(op, trades, event)
		}
		if err != nil {
			return p, fmt.Errorf("event seq %d (%c, order %d): %w", event.Seq, event.Type, event.OrderID, err)
		}
		if op == replay.OpSkip {
			p.skipped++
		}
		p.eventsDone++
	}
	return p, nil
}

// checkTrades checks the trades of an operation against the feed: adds and replaces must not trade, and a replayed
// execution must trade exactly once, against the order the feed executed, for the executed size at its price.
func checkTrades(op replay.Op, trades []orderbook.Trade, event *replay.Event) error {
	switch op {
	case replay.OpAdd, replay.OpReplace:
		if len(trades) > 0 {
			return fmt.Errorf("%c produced %d trades, the feed shows none", event.Type, len(trades))
		}
	case replay.OpMatch:
		return checkExecution(trades, event)
	case replay.OpSkip, replay.OpReduce, replay.OpCancel:
	}
	return nil
}

// checkExecution checks that a replayed execution traded exactly once, against the order the feed executed.
func checkExecution(trades []orderbook.Trade, event *replay.Event) error {
	if len(trades) != 1 {
		return fmt.Errorf("execution produced %d trades, want 1", len(trades))
	}
	trade := trades[0]
	resting := trade.Ask.OrderID
	if event.Side == 'B' {
		resting = trade.Bid.OrderID
	}
	if resting != replay.OrderUUID(event.OrderID) {
		return fmt.Errorf("execution traded against %v, want order %d", resting, event.OrderID)
	}
	if trade.Quantity != int64(event.Size) || trade.Price != event.Price {
		return fmt.Errorf("execution traded %d at %d, want %d at %d", trade.Quantity, trade.Price, event.Size, event.Price)
	}
	return nil
}

// checkQuote compares the book's best bid and ask with a BBO row.
func checkQuote(book replay.OrderBook, quote *replay.BBO) error {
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
