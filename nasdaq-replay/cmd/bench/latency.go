package main

import (
	"fmt"
	"time"

	"github.com/HdrHistogram/hdrhistogram-go"

	"github.com/Murlokich/Dixchange/nasdaq-replay/replay"
)

const (
	// The histograms' range and precision: 1 ns to 1 s, every value kept to 3 significant digits (an error of at most
	// 0.1%). A latency above the maximum fails the run, so no outlier is ever dropped.
	minLatency    = int64(time.Nanosecond)
	maxLatency    = int64(time.Second)
	latencyDigits = 3

	// clockSamples is the number of empty measurements the clock's own cost is taken from.
	clockSamples = 1_000_000
)

// operationLatencies holds one histogram per book operation, indexed by replay.Operation.
type operationLatencies [replay.NumberOfOperations]*hdrhistogram.Histogram

// runLatency times every event on its own: one clock read before and one after its replay.Apply, recorded in the
// histogram of the book operation the event became. Recording is outside the timed part. The histograms collect all
// passes; the total over all operations is merged from them at the end. Preparing a pass's book (newBook) is not timed.
//
// A recorded latency includes the cost of reading the clock, which is not small next to the cheapest operations. It is
// measured with an empty operation and only printed, not written to the CSV: it describes the machine, not the
// structure. It is not subtracted either: it is about the same for every structure, so differences between structures
// are not affected. The clock also slows the replay down as a whole, so throughput comes from the throughput mode, not
// from here.
func runLatency(newBook bookFunc, passes int, events []replay.Event, symbol string) (result, error) {
	clock, err := clockLatency()
	if err != nil {
		return result{}, err
	}
	var latencies operationLatencies
	for op := range latencies {
		latencies[op] = newHistogram()
	}
	for pass := range passes {
		book, err := newBook()
		if err != nil {
			return result{}, fmt.Errorf("pass %d: %w", pass+1, err)
		}
		if err := recordAll(&latencies, book, events, symbol); err != nil {
			return result{}, fmt.Errorf("pass %d: %w", pass+1, err)
		}
	}
	return latencyResult(passes, clock, &latencies), nil
}

// recordAll applies every event to the book, ignoring the trades, and records how long each one took. The clock is
// read as time.Since a fixed start: that reads only the monotonic clock, which is cheaper than time.Now.
func recordAll(latencies *operationLatencies, book replay.OrderBook, events []replay.Event, symbol string) error {
	base := time.Now()
	for i := range events {
		event := &events[i]
		start := time.Since(base)
		op, _, err := replay.Apply(book, event, symbol)
		elapsed := time.Since(base) - start
		if err != nil {
			return eventError(event, err)
		}
		if err = latencies[op].RecordValue(int64(elapsed)); err != nil {
			return eventError(event, err)
		}
	}
	return nil
}

// clockLatency records what recordAll would record for an operation that does nothing.
func clockLatency() (*hdrhistogram.Histogram, error) {
	h := newHistogram()
	base := time.Now()
	for range clockSamples {
		start := time.Since(base)
		elapsed := time.Since(base) - start
		if err := h.RecordValue(int64(elapsed)); err != nil {
			return nil, fmt.Errorf("clock: %w", err)
		}
	}
	return h, nil
}

func newHistogram() *hdrhistogram.Histogram {
	return hdrhistogram.New(minLatency, maxLatency, latencyDigits)
}

// latencyResult returns the metrics: the passes and the statistics of all operations together (all_*) and of each
// operation (add_*, match_*, ...). Events that became no operation (replay.SkipOperation) are left out; an operation
// that never occurred has no metrics. The summary has only the passes and all_*, and the clock's own statistics on a
// second line.
func latencyResult(passes int, clock *hdrhistogram.Histogram, latencies *operationLatencies) result {
	operations := []struct {
		name string
		op   replay.Operation
	}{
		{"add", replay.AddOperation},
		{"match", replay.MatchOperation},
		{"reduce", replay.ReduceOperation},
		{"cancel", replay.CancelOperation},
		{"replace", replay.ReplaceOperation},
	}
	all := newHistogram()
	for _, o := range operations {
		all.Merge(latencies[o.op]) // same range and precision, so no value is dropped
	}
	metrics := append([]metric{{name: "passes", value: float64(passes)}}, statistics("all", all)...)
	summary := formatMetrics(metrics) + "\n  " + formatMetrics(statistics("clock", clock))
	for _, o := range operations {
		metrics = append(metrics, statistics(o.name, latencies[o.op])...)
	}
	return result{metrics: metrics, summary: summary}
}

// statistics returns the number of recorded values, their mean, percentiles and maximum, named <operation>_<statistic>.
func statistics(operation string, h *hdrhistogram.Histogram) []metric {
	if h.TotalCount() == 0 {
		return nil
	}
	metrics := []metric{
		{name: operation + "_events", value: float64(h.TotalCount())},
		{name: operation + "_mean_ns", value: h.Mean()},
	}
	for _, percentile := range []float64{50, 90, 99, 99.9, 99.99} {
		metrics = append(metrics, metric{
			name:  operation + "_p" + formatValue(percentile) + "_ns",
			value: float64(h.ValueAtPercentile(percentile)),
		})
	}
	return append(metrics, metric{name: operation + "_max_ns", value: float64(h.Max())})
}
