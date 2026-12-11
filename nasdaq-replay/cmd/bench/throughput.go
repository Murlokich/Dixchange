package main

import (
	"fmt"
	"runtime"
	"time"

	"github.com/Murlokich/Dixchange/nasdaq-replay/replay"
)

// runThroughput times every pass with one clock read before and one after its loop and adds the times up; nothing runs
// inside the loop but the replay. Preparing a pass's book (newBook) is not timed. events is the number of measured
// events over all passes.
//
// Outside the timed part it also records the GC's work (see gc.go): the GC counters are read right before the clock
// starts and right after it stops, and the differences are summed over the passes; after each pass, whether a GC cycle
// was still running is counted. gomaxprocs is recorded with them: the GC uses a quarter of the Ps, and the pause CPU
// time is the pause times GOMAXPROCS.
func runThroughput(newBook bookFunc, passes int, events []replay.Event, symbol string) (result, error) {
	var elapsed time.Duration
	gc := newGCRecorder()
	for pass := range passes {
		book, err := newBook()
		if err != nil {
			return result{}, fmt.Errorf("pass %d: %w", pass+1, err)
		}
		gc.readBefore()
		start := time.Now()
		err = replayAll(book, events, symbol)
		elapsed += time.Since(start)
		gc.readAfter()
		if err != nil {
			return result{}, fmt.Errorf("pass %d: %w", pass+1, err)
		}
		gc.countUnfinished()
	}
	total := passes * len(events)
	metrics := []metric{
		{name: "passes", value: float64(passes)},
		{name: "events", value: float64(total)},
		{name: "total_s", value: elapsed.Seconds()},
		{name: "ns_per_event", value: float64(elapsed.Nanoseconds()) / float64(total)},
	}
	gcMetrics := append([]metric{{name: "gomaxprocs", value: float64(runtime.GOMAXPROCS(0))}}, gc.metrics()...)
	summary := formatMetrics(metrics) + "\n  " + formatMetrics(gcMetrics)
	return result{metrics: append(metrics, gcMetrics...), summary: summary}, nil
}
