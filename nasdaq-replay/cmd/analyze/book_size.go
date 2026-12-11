package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/HdrHistogram/hdrhistogram-go"

	"github.com/Murlokich/Dixchange/nasdaq-replay/replay"
)

const (
	// sizeCSV is the file the size points of every symbol are written to. It is overwritten on every run.
	sizeCSV = "nasdaq-replay/results/book_size.csv"
	// sizePoints is the number of points per symbol, spread evenly over the day's events.
	sizePoints = 200

	// The size histograms' range and precision. With 5 significant digits every value up to 262,143 is kept exactly; a
	// larger value is rounded by at most 0.001%, and a value above maxSize fails the run.
	maxSize    = 10_000_000
	sizeDigits = 5
)

// sizePercentiles are the percentiles reported for every size, besides the maximum.
func sizePercentiles() []float64 {
	return []float64{50, 95, 99.9, 99.99}
}

// bookSize is the size of the book after one event: price levels per side and resting orders on both sides.
type bookSize struct {
	bids, asks, orders int
}

func sizeOf(book replay.OrderBook) bookSize {
	bids, asks := book.GetDepth()
	return bookSize{bids: bids, asks: asks, orders: book.GetOrdersCount()}
}

// sizePoint is the book's size after the event with the given seq.
type sizePoint struct {
	seq  uint64
	size bookSize
}

// pointIndex returns the index of the event after which point p (0 to sizePoints-1) is taken: the points split the
// day's events into equal parts, the last one is after the last event.
func pointIndex(p, events int) int {
	return (p+1)*events/sizePoints - 1
}

// sizeHistograms records the book's size after every measured event, one histogram per quantity.
type sizeHistograms struct {
	bids, asks, orders *hdrhistogram.Histogram
}

func newSizeHistograms() sizeHistograms {
	newHistogram := func() *hdrhistogram.Histogram { return hdrhistogram.New(1, maxSize, sizeDigits) }
	return sizeHistograms{bids: newHistogram(), asks: newHistogram(), orders: newHistogram()}
}

func (h sizeHistograms) record(s bookSize) error {
	return errors.Join(
		h.bids.RecordValue(int64(s.bids)),
		h.asks.RecordValue(int64(s.asks)),
		h.orders.RecordValue(int64(s.orders)),
	)
}

// sizeStatistics is the distribution of one size over the measured events: its value at each of sizePercentiles and
// its maximum.
type sizeStatistics struct {
	name        string
	percentiles []int64
	max         int64
}

// statistics summarises the histograms, so that they need not be kept.
func (h sizeHistograms) statistics() []sizeStatistics {
	quantities := []struct {
		name      string
		histogram *hdrhistogram.Histogram
	}{
		{"bid levels", h.bids},
		{"ask levels", h.asks},
		{"orders", h.orders},
	}
	statistics := make([]sizeStatistics, 0, len(quantities))
	for _, q := range quantities {
		s := sizeStatistics{name: q.name, max: q.histogram.Max()}
		for _, percentile := range sizePercentiles() {
			s.percentiles = append(s.percentiles, q.histogram.ValueAtPercentile(percentile))
		}
		statistics = append(statistics, s)
	}
	return statistics
}

// sizeTable returns the rows of the size table: one per symbol and quantity.
func sizeTable(analyses []analysis) ([]string, [][]string) {
	header := []string{"SYMBOL", "SIZE"}
	for _, percentile := range sizePercentiles() {
		header = append(header, "P"+strconv.FormatFloat(percentile, 'f', -1, 64))
	}
	header = append(header, "MAX")
	var rows [][]string
	for _, a := range analyses {
		for _, s := range a.sizes {
			row := []string{a.symbol, s.name}
			for _, value := range s.percentiles {
				row = append(row, formatCount(int(value)))
			}
			rows = append(rows, append(row, formatCount(int(s.max))))
		}
	}
	return header, rows
}

// writeSizeCSV writes the size points of every symbol to path, replacing the file: one row per point.
func writeSizeCSV(path string, analyses []analysis) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	rows := [][]string{{"symbol", "point", "seq", "bid_levels", "ask_levels", "orders"}}
	for _, a := range analyses {
		for i, p := range a.points {
			rows = append(rows, []string{
				a.symbol, strconv.Itoa(i + 1), strconv.FormatUint(p.seq, 10),
				strconv.Itoa(p.size.bids), strconv.Itoa(p.size.asks), strconv.Itoa(p.size.orders),
			})
		}
	}
	if err := w.WriteAll(rows); err != nil {
		return errors.Join(fmt.Errorf("%s: %w", path, err), f.Close())
	}
	return f.Close()
}
