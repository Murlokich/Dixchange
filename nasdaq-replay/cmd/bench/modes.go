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

// mode replays the events into the book, which is new and empty, and returns what it measured. A mode owns the whole
// measured replay: its own loop and everything it measures around or inside it, so one mode's instrumentation never
// runs in another mode's loop.
type mode func(book replay.OrderBook, events []replay.Event, symbol string) ([]metric, error)

// modes returns every mode by name.
func modes() map[string]mode {
	return map[string]mode{
		"throughput": runThroughput,
	}
}

// runThroughput times the whole replay with one clock read before and one after the loop; nothing runs inside the
// loop but the replay.
func runThroughput(book replay.OrderBook, events []replay.Event, symbol string) ([]metric, error) {
	start := time.Now()
	err := replayAll(book, events, symbol)
	elapsed := time.Since(start)
	if err != nil {
		return nil, err
	}
	return []metric{
		{name: "events", value: float64(len(events))},
		{name: "total_s", value: elapsed.Seconds()},
		{name: "ns_per_event", value: float64(elapsed.Nanoseconds()) / float64(len(events))},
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
