package main

import (
	"fmt"
	"time"

	"github.com/Murlokich/Dixchange/nasdaq-replay/replay"
)

// runThroughput times every pass with one clock read before and one after its loop and adds the times up; nothing runs
// inside the loop but the replay. Preparing a pass's book (newBook) is not timed. events is the number of measured
// events over all passes.
func runThroughput(newBook bookFunc, passes int, events []replay.Event, symbol string) (result, error) {
	var elapsed time.Duration
	for pass := range passes {
		book, err := newBook()
		if err != nil {
			return result{}, fmt.Errorf("pass %d: %w", pass+1, err)
		}
		start := time.Now()
		err = replayAll(book, events, symbol)
		elapsed += time.Since(start)
		if err != nil {
			return result{}, fmt.Errorf("pass %d: %w", pass+1, err)
		}
	}
	total := passes * len(events)
	metrics := []metric{
		{name: "passes", value: float64(passes)},
		{name: "events", value: float64(total)},
		{name: "total_s", value: elapsed.Seconds()},
		{name: "ns_per_event", value: float64(elapsed.Nanoseconds()) / float64(total)},
	}
	return result{metrics: metrics, summary: formatMetrics(metrics)}, nil
}
