// Command analyze replays the Nasdaq input files (see replay.InputDir) once per symbol and counts the calls the order
// book makes to its price-level structure: Get, Put (a new level), Delete (a removed level) and best-price reads (Min
// or Max). The counts depend only on the book's logic, not on the structure, so the book is built on one structure,
// google/btree. Nothing is checked: the events are applied with replay.Apply and the trades are ignored (validation is
// cmd/validate). Only the measured events count (see replay.MeasuredFromSeq); they are split into 4 segments of about
// the same number of events, and each segment reports its calls, each with its share of the segment's events.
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

const (
	// analyzedStructure is the structure the book is built on; any would give the same counts.
	analyzedStructure = "google/btree"

	// segmentCount is the number of segments the measured events are split into.
	segmentCount = 4
)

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
	var b strings.Builder
	for i, symbol := range symbols {
		a, err := analyzeSymbol(symbol, structure)
		if err != nil {
			log.Fatalf("%s: %v", symbol.Name, err)
		}
		if i > 0 {
			b.WriteString("\n\n")
		}
		writeAnalysis(&b, a)
	}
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

func (c levelCounts) add(other levelCounts) levelCounts {
	return levelCounts{
		get:    c.get + other.get,
		put:    c.put + other.put,
		delete: c.delete + other.delete,
		best:   c.best + other.best,
	}
}

// segment holds a segment's number of events and the structure calls they made.
type segment struct {
	events int
	counts levelCounts
}

// analysis is one symbol's result: the seq after which events are measured, and the measured segments.
type analysis struct {
	symbol       string
	measuredFrom uint64
	unmeasured   int // events up to measuredFrom: applied, not counted
	segments     []segment
}

// counter is where the countingLevels of both sides add their calls: the counts of the current segment, or a discarded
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
// replay.MeasuredFromSeq are applied without being counted; the rest are split into segmentCount segments of
// n/segmentCount events (the remainder spread over the first segments), each counted on its own.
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
	a.segments = make([]segment, segmentCount)
	measured := len(input.Events) - a.unmeasured
	for i := range a.segments {
		a.segments[i].events = measured / segmentCount
		if i < measured%segmentCount {
			a.segments[i].events++
		}
	}

	var discarded levelCounts
	c := &counter{current: &discarded}
	book := orderbook.NewBook(entity.Pair{},
		countingLevels{inner: asks, counter: c}, countingLevels{inner: bids, counter: c})
	current, segmentEnd := -1, a.unmeasured
	for i := range input.Events {
		for current+1 < len(a.segments) && i == segmentEnd {
			current++
			c.current = &a.segments[current].counts
			segmentEnd += a.segments[current].events
		}
		event := &input.Events[i]
		if _, _, err := replay.Apply(book, event, symbol.Name); err != nil {
			err = fmt.Errorf("event seq %d (%c, order %d): %w", event.Seq, event.Type, event.OrderID, err)
			return analysis{}, errors.Join(err, release())
		}
	}
	return a, release()
}

// writeAnalysis writes the symbol's header (measured events and events per segment), one row per segment and a total
// row.
func writeAnalysis(b *strings.Builder, a analysis) {
	const indent = "  "
	var total segment
	for _, seg := range a.segments {
		total.events += seg.events
		total.counts = total.counts.add(seg.counts)
	}

	fmt.Fprintf(b, "%s: %s events measured", a.symbol, formatCount(total.events))
	if a.unmeasured > 0 {
		fmt.Fprintf(b, " (after seq %s; the %s events before are applied, not counted)",
			groupDigits(strconv.FormatUint(a.measuredFrom, 10)), formatCount(a.unmeasured))
	}
	fmt.Fprintf(b, ", %d segments of ~%s events\n", len(a.segments), formatCount(total.events/len(a.segments)))

	header := []string{"SEGMENT", "GET", "PUT", "DELETE", "BEST", "CALLS"}
	rows := make([][]string, 0, len(a.segments)+1)
	for i, seg := range a.segments {
		rows = append(rows, segmentRow(strconv.Itoa(i+1), seg))
	}
	rows = append(rows, segmentRow("TOTAL", total))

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
}

// segmentRow returns a segment's row: each count followed by its share of the segment's events.
func segmentRow(name string, seg segment) []string {
	return []string{
		name, withShare(seg.counts.get, seg.events), withShare(seg.counts.put, seg.events),
		withShare(seg.counts.delete, seg.events), withShare(seg.counts.best, seg.events),
		withShare(seg.counts.total(), seg.events),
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
