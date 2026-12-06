// Command analyze replays the Nasdaq input files (see replay.InputDir) once per symbol and counts the calls the order
// book makes to its price-level structure: Get, Put (a new level), Delete (a removed level) and best-price reads (Min
// or Max). The counts depend only on the book's logic, not on the structure, so the book is built on one structure,
// google/btree. Nothing is checked: the events are applied with replay.Apply and the trades are ignored (validation is
// cmd/validate). Only the measured events count (see replay.MeasuredFromSeq). It prints one row per symbol: the
// measured events and the calls of each kind, each with its share of the measured events.
// Run it from the repository root: make analyze-replay.
package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/Murlokich/Dixchange/internal/domain/entity"
	orderbook "github.com/Murlokich/Dixchange/internal/matching_engine/order_book"
	"github.com/Murlokich/Dixchange/nasdaq-replay/replay"
)

// analyzedStructure is the structure the book is built on; any would give the same counts.
const analyzedStructure = "google/btree"

func main() {
	log.SetFlags(0)

	structure, err := findStructure(analyzedStructure)
	if err != nil {
		log.Fatal(err)
	}
	symbols, err := replay.Symbols()
	if err != nil {
		log.Fatal(err)
	}
	analyses := make([]analysis, 0, len(symbols))
	for _, symbol := range symbols {
		a, err := analyzeSymbol(symbol, structure)
		if err != nil {
			log.Fatalf("%s: %v", symbol.Name, err)
		}
		analyses = append(analyses, a)
	}
	var b strings.Builder
	writeAnalyses(&b, analyses)
	if _, err := io.WriteString(os.Stdout, b.String()); err != nil {
		log.Fatal(err)
	}
}

func findStructure(name string) (replay.Structure, error) {
	for _, s := range replay.Structures() {
		if s.Name == name {
			return s, nil
		}
	}
	return replay.Structure{}, fmt.Errorf("no structure %q in replay.Structures", name)
}

// levelCounts counts the calls to a book's price-level structures, both sides together. Len is not counted: it reads
// a stored count in every structure.
type levelCounts struct {
	get    int
	put    int
	delete int
	best   int // Min or Max
}

func (c levelCounts) total() int {
	return c.get + c.put + c.delete + c.best
}

// analysis is one symbol's result: the seq after which events are measured, the measured events and their calls.
type analysis struct {
	symbol       string
	measuredFrom uint64
	unmeasured   int // events up to measuredFrom: applied, not counted
	events       int // measured events
	counts       levelCounts
}

// counter is where the countingLevels of both sides add their calls: the analysis's counts, or a discarded
// levelCounts before the measured events start.
type counter struct {
	current *levelCounts
}

// countingLevels wraps a side's price-level structure, counts every call to it and forwards the call.
type countingLevels struct {
	inner   orderbook.PriceLevels
	counter *counter
}

func (c countingLevels) Len() int {
	return c.inner.Len()
}

func (c countingLevels) Get(price int64) (*orderbook.PriceLevel, bool) {
	c.counter.current.get++
	return c.inner.Get(price)
}

func (c countingLevels) Put(price int64, level *orderbook.PriceLevel) {
	c.counter.current.put++
	c.inner.Put(price, level)
}

func (c countingLevels) Delete(price int64) bool {
	c.counter.current.delete++
	return c.inner.Delete(price)
}

func (c countingLevels) Min() (int64, *orderbook.PriceLevel, bool) {
	c.counter.current.best++
	return c.inner.Min()
}

func (c countingLevels) Max() (int64, *orderbook.PriceLevel, bool) {
	c.counter.current.best++
	return c.inner.Max()
}

// analyzeSymbol replays the symbol's events into a new book on structure s with counting sides. The events up to
// replay.MeasuredFromSeq are applied without being counted; the rest are counted.
func analyzeSymbol(symbol replay.Symbol, s replay.Structure) (analysis, error) {
	input, release, err := replay.Load(symbol)
	if err != nil {
		return analysis{}, err
	}
	prices := replay.PriceRangeOf(input.Events)
	asks, err := s.NewLevels(prices, false)
	if err != nil {
		return analysis{}, errors.Join(err, release())
	}
	bids, err := s.NewLevels(prices, true)
	if err != nil {
		return analysis{}, errors.Join(err, release())
	}

	a := analysis{symbol: symbol.Name, measuredFrom: replay.MeasuredFromSeq(symbol.Name)}
	for a.unmeasured < len(input.Events) && input.Events[a.unmeasured].Seq <= a.measuredFrom {
		a.unmeasured++
	}
	a.events = len(input.Events) - a.unmeasured

	var discarded levelCounts
	c := &counter{current: &discarded}
	book := orderbook.NewBook(entity.Pair{},
		countingLevels{inner: asks, counter: c}, countingLevels{inner: bids, counter: c})
	for i := range input.Events {
		if i == a.unmeasured {
			c.current = &a.counts
		}
		event := &input.Events[i]
		if _, _, err := replay.Apply(book, event, symbol.Name); err != nil {
			err = fmt.Errorf("event seq %d (%c, order %d): %w", event.Seq, event.Type, event.OrderID, err)
			return analysis{}, errors.Join(err, release())
		}
	}
	return a, release()
}

// writeAnalyses writes one row per symbol (measured events, then each kind of call with its share of them), followed
// by a note for every symbol whose first events are not counted.
func writeAnalyses(b *strings.Builder, analyses []analysis) {
	const indent = ""
	header := []string{"SYMBOL", "EVENTS", "GET", "PUT", "DELETE", "BEST", "CALLS"}
	rows := make([][]string, 0, len(analyses))
	for _, a := range analyses {
		rows = append(rows, []string{
			a.symbol, formatCount(a.events), withShare(a.counts.get, a.events), withShare(a.counts.put, a.events),
			withShare(a.counts.delete, a.events), withShare(a.counts.best, a.events),
			withShare(a.counts.total(), a.events),
		})
	}

	widths := make([]int, len(header))
	for _, row := range append([][]string{header}, rows...) {
		for i, cell := range row {
			widths[i] = max(widths[i], len(cell))
		}
	}
	writeRow(b, indent, header, widths)
	for _, row := range rows {
		writeRow(b, indent, row, widths)
	}

	for _, a := range analyses {
		if a.unmeasured > 0 {
			fmt.Fprintf(b, "\n%s: counted after seq %s; the %s events before are applied, not counted.\n",
				a.symbol, groupDigits(strconv.FormatUint(a.measuredFrom, 10)), formatCount(a.unmeasured))
		}
	}
}

// withShare formats calls followed by calls / events as a percentage with one decimal, e.g. "1,234 (56.7%)". The share
// can exceed 100%: one event can make several calls. Without events it is "-".
func withShare(calls, events int) string {
	share := "-"
	if events > 0 {
		share = strconv.FormatFloat(float64(calls)/float64(events)*100, 'f', 1, 64) + "%"
	}
	return formatCount(calls) + " (" + share + ")"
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

// formatCount formats a non-negative count with thousands separators, e.g. 1234567 -> "1,234,567".
func formatCount(n int) string {
	return groupDigits(strconv.Itoa(n))
}

// groupDigits puts thousands separators into a string of digits, e.g. "1234567" -> "1,234,567".
func groupDigits(digits string) string {
	var b strings.Builder
	for i, digit := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(digit)
	}
	return b.String()
}
