package main

import (
	"fmt"
	"time"

	"github.com/Murlokich/Dixchange/nasdaq-replay/replay"
)

// metric is one measured value of a run; each becomes one CSV row.
type metric struct {
	name  string
	value float64
}

// bookFunc returns a new book holding the state just before the measured events. It also collects the previous pass's
// book, so it must be called outside whatever the mode measures, with the previous book no longer referenced.
type bookFunc func() (replay.OrderBook, error)

// mode replays the measured events passes times, each time into a new book from newBook, and returns what it measured
// over all passes together. A mode owns the measured replays: its own loop and everything it measures around or inside
// it, so one mode's instrumentation never runs in another mode's loop.
type mode func(newBook bookFunc, passes int, events []replay.Event, symbol string) ([]metric, error)

// modes returns every mode by name.
func modes() map[string]mode {
	return map[string]mode{
		"throughput": runThroughput,
	}
}

// runThroughput times every pass with one clock read before and one after its loop and adds the times up; nothing runs
// inside the loop but the replay. Preparing a pass's book (newBook) is not timed. events is the number of measured
// events over all passes.
func runThroughput(newBook bookFunc, passes int, events []replay.Event, symbol string) ([]metric, error) {
	var elapsed time.Duration
	for pass := range passes {
		book, err := newBook()
		if err != nil {
			return nil, fmt.Errorf("pass %d: %w", pass+1, err)
		}
		start := time.Now()
		err = replayAll(book, events, symbol)
		elapsed += time.Since(start)
		if err != nil {
			return nil, fmt.Errorf("pass %d: %w", pass+1, err)
		}
	}
	total := passes * len(events)
	return []metric{
		{name: "passes", value: float64(passes)},
		{name: "events", value: float64(total)},
		{name: "total_s", value: elapsed.Seconds()},
		{name: "ns_per_event", value: float64(elapsed.Nanoseconds()) / float64(total)},
	}, nil
}

// replayAll applies every event to the book, ignoring the trades.
func replayAll(book replay.OrderBook, events []replay.Event, symbol string) error {
	for i := range events {
		event := &events[i]
		if _, _, err := replay.Apply(book, event, symbol); err != nil {
			return fmt.Errorf("event seq %d (%c, order %d): %w", event.Seq, event.Type, event.OrderID, err)
		}
	}
	return nil
}
