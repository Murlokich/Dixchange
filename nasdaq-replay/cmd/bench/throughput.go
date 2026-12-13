package main

import (
	"errors"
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
//
// It also counts CPU events of the replay's own thread (see counters.go): the counters are switched on right before
// the clock starts and off right after it stops, inside the GC reads, and read once at the end. The replay goroutine
// stays on one OS thread for the whole run (runtime.LockOSThread), since the counters follow a thread, not a
// goroutine. If the kernel does not allow the counters, the run goes on without them and says so.
func runThroughput(newBook bookFunc, passes int, events []replay.Event, symbol string) (result, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hw, hwErr := openHWGroup()

	var elapsed time.Duration
	gc := newGCRecorder()
	for pass := range passes {
		book, err := newBook()
		if err != nil {
			return result{}, errors.Join(fmt.Errorf("pass %d: %w", pass+1, err), hw.close())
		}
		gc.readBefore()
		if err = hw.enable(); err != nil {
			return result{}, errors.Join(err, hw.close())
		}
		start := time.Now()
		err = replayAll(book, events, symbol)
		elapsed += time.Since(start)
		err = errors.Join(err, hw.disable())
		gc.readAfter()
		if err != nil {
			return result{}, errors.Join(fmt.Errorf("pass %d: %w", pass+1, err), hw.close())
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
	metrics = append(metrics, gcMetrics...)

	if hwErr != nil {
		return result{metrics: metrics, summary: summary + "\n  no CPU counters: " + hwErr.Error()}, nil
	}
	hwMetrics, err := hw.metrics()
	if err = errors.Join(err, hw.close()); err != nil {
		return result{}, err
	}
	return result{metrics: append(metrics, hwMetrics...), summary: summary + "\n  " + formatMetrics(hwMetrics)}, nil
}
