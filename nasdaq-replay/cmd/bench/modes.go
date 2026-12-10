package main

import (
	"fmt"
	"slices"

	"github.com/Murlokich/Dixchange/nasdaq-replay/replay"
)

// metric is one measured value of a run; each becomes one CSV row.
type metric struct {
	name  string
	value float64
}

// result is what a mode returns: the metrics for the CSV, and the text printed after the run.
type result struct {
	metrics []metric
	summary string
}

// bookFunc returns a new book holding the state just before the measured events. It also collects the previous pass's
// book, so it must be called outside whatever the mode measures, with the previous book no longer referenced.
type bookFunc func() (replay.OrderBook, error)

// mode replays the measured events passes times, each time into a new book from newBook, and returns what it measured
// over all passes together. A mode owns the measured replays: its own loop and everything it measures around or inside
// it, so one mode's instrumentation never runs in another mode's loop.
type mode func(newBook bookFunc, passes int, events []replay.Event, symbol string) (result, error)

// modes returns every mode by name.
func modes() map[string]mode {
	return map[string]mode{
		"throughput": runThroughput,
		"latency":    runLatency,
	}
}

// modeNames returns the names of the modes, sorted.
func modeNames() []string {
	names := make([]string, 0, len(modes()))
	for name := range modes() {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// replayAll applies every event to the book, ignoring the trades.
func replayAll(book replay.OrderBook, events []replay.Event, symbol string) error {
	for i := range events {
		event := &events[i]
		if _, _, err := replay.Apply(book, event, symbol); err != nil {
			return eventError(event, err)
		}
	}
	return nil
}

// eventError adds to err the event it happened on.
func eventError(event *replay.Event, err error) error {
	return fmt.Errorf("event seq %d (%c, order %d): %w", event.Seq, event.Type, event.OrderID, err)
}
