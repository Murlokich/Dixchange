package main

import (
	"math"
	"runtime"
	"runtime/metrics"
)

// gcCounter is a cumulative runtime/metrics value the throughput mode records the per-pass difference of, summed over
// all passes, under name.
type gcCounter struct {
	name   string
	metric string
}

// gcCounters lists the recorded counters. All are raw; values derived from them (pause wall time, GC delay, background
// GC work, per event) are left to the analysis, so their definitions can change without new runs.
//
// The CPU classes (/cpu/classes/gc/...) are estimates, and the runtime adds a cycle's mark work (assist, dedicated,
// idle) to them only when the cycle finishes (runtime/mgc.go, gcMarkTermination); metrics.Read returns that snapshot
// (runtime/metrics.go, cpuStatsAggregate.compute). A cycle still running when the timer stops is finished outside the
// pass, so it is in no pass: gc_unfinished_cycles counts those cycles. Pause time is added at the end of each pause,
// so it is current. /cpu/classes/gc/mark/dedicated includes the fractional workers.
func gcCounters() []gcCounter {
	return []gcCounter{
		{"gc_automatic_cycles", "/gc/cycles/automatic:gc-cycles"},
		{"gc_cpu_assist_s", "/cpu/classes/gc/mark/assist:cpu-seconds"},
		{"gc_cpu_dedicated_s", "/cpu/classes/gc/mark/dedicated:cpu-seconds"},
		{"gc_cpu_idle_s", "/cpu/classes/gc/mark/idle:cpu-seconds"},
		{"gc_cpu_pause_s", "/cpu/classes/gc/pause:cpu-seconds"},
		{"gc_cpu_total_s", "/cpu/classes/gc/total:cpu-seconds"},
		{"allocs_bytes", "/gc/heap/allocs:bytes"},
		{"allocs_objects", "/gc/heap/allocs:objects"},
	}
}

const (
	gcPausesMetric    = "/sched/pauses/total/gc:seconds"
	gcPausesSampleIdx = 0 // the pause histogram is the first sample, the counters follow
)

// gcRecorder reads the GC counters right before a pass's timer starts and right after it stops, and sums the
// differences over the passes. Everything is allocated, and read once, in newGCRecorder: later reads reuse the samples
// and their histograms and do not allocate (checked with testing.AllocsPerRun, Go 1.26).
type gcRecorder struct {
	counters      []gcCounter
	before, after []metrics.Sample // pause histogram, then the counters
	totals        []float64        // per counter: sum of the passes' differences
	pauses        []uint64         // per histogram bucket: sum of the passes' differences
	buckets       []float64        // the histogram's bucket boundaries, len(pauses)+1
	cycles        []metrics.Sample // the automatic cycle counter alone, for unfinishedCycles
	unfinished    uint64
}

func newGCRecorder() *gcRecorder {
	counters := gcCounters()
	samples := func() []metrics.Sample {
		s := make([]metrics.Sample, 0, len(counters)+1)
		s = append(s, metrics.Sample{Name: gcPausesMetric})
		for _, c := range counters {
			s = append(s, metrics.Sample{Name: c.metric})
		}
		return s
	}
	r := &gcRecorder{
		counters: counters,
		before:   samples(),
		after:    samples(),
		totals:   make([]float64, len(counters)),
		cycles:   []metrics.Sample{{Name: automaticCycles}},
	}
	// The first read of each sample sets up its histogram (and the runtime's metric tables), which allocates.
	metrics.Read(r.before)
	metrics.Read(r.after)
	metrics.Read(r.cycles)
	histogram := r.before[gcPausesSampleIdx].Value.Float64Histogram()
	r.buckets = histogram.Buckets
	r.pauses = make([]uint64, len(histogram.Counts))
	return r
}

// readBefore reads the counters right before the timer starts.
func (r *gcRecorder) readBefore() {
	metrics.Read(r.before)
}

// readAfter reads the counters right after the timer stops and adds the pass's differences to the totals.
func (r *gcRecorder) readAfter() {
	metrics.Read(r.after)
	for i := range r.counters {
		r.totals[i] += sampleValue(r.after[i+1]) - sampleValue(r.before[i+1])
	}
	before := r.before[gcPausesSampleIdx].Value.Float64Histogram().Counts
	after := r.after[gcPausesSampleIdx].Value.Float64Histogram().Counts
	for i := range r.pauses {
		r.pauses[i] += after[i] - before[i]
	}
}

// countUnfinished, called after readAfter, counts whether an automatic GC cycle was still running when the timer
// stopped: runtime.GC first finishes the running cycle (counted as automatic, as the runtime started it), then runs a
// forced one. Nothing allocates in between, so no other cycle can start. It runs after the pass's numbers are read and
// before the next pass's setup collects the heap anyway, so it changes neither.
func (r *gcRecorder) countUnfinished() {
	metrics.Read(r.cycles)
	before := r.cycles[0].Value.Uint64()
	runtime.GC()
	metrics.Read(r.cycles)
	r.unfinished += r.cycles[0].Value.Uint64() - before
}

// metrics returns the totals over all passes: the counters, the unfinished cycles and the pauses (count, an estimated
// total from the bucket midpoints, the maximum as the upper bound of the highest non-empty bucket).
func (r *gcRecorder) metrics() []metric {
	out := make([]metric, 0, len(r.counters)+4) //nolint:mnd // the counters, unfinished cycles and 3 pause values
	for i, c := range r.counters {
		out = append(out, metric{name: c.name, value: r.totals[i]})
	}
	count, sum, maxPause := pauseStatistics(r.pauses, r.buckets)
	return append(out,
		metric{name: "gc_unfinished_cycles", value: float64(r.unfinished)},
		metric{name: "gc_pauses", value: float64(count)},
		metric{name: "gc_pause_est_s", value: sum},
		metric{name: "gc_pause_max_s", value: maxPause},
	)
}

// pauseStatistics returns the number of pauses in the counts, their estimated total (each bucket's count times its
// midpoint; for the open first and last buckets, their finite bound) and the upper bound of the highest non-empty
// bucket (its lower bound if it is the open last one), in seconds.
func pauseStatistics(counts []uint64, buckets []float64) (uint64, float64, float64) {
	var count uint64
	var sum, maxPause float64
	for i, n := range counts {
		if n == 0 {
			continue
		}
		low, high := buckets[i], buckets[i+1]
		mid := (low + high) / 2 //nolint:mnd // midpoint
		switch {
		case math.IsInf(low, -1):
			mid = high
		case math.IsInf(high, 1):
			mid, high = low, low
		}
		count += n
		sum += float64(n) * mid
		maxPause = high
	}
	return count, sum, maxPause
}

// sampleValue returns a counter sample's value as a float64 (the counters are uint64 or float64 kinds).
func sampleValue(s metrics.Sample) float64 {
	if s.Value.Kind() == metrics.KindUint64 {
		return float64(s.Value.Uint64())
	}
	return s.Value.Float64()
}
