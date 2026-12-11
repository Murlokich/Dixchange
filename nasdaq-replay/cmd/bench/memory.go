package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/Murlokich/Dixchange/nasdaq-replay/replay"
)

// The memory command measures how the replay uses memory in a natural run, with the default GC settings. Nothing is
// timed. Measuring may be slow, but it never allocates in the measured window, so the replay's allocations are the
// window's allocations. It runs one pass per process: one replay of the symbol's whole day into a new book (no
// warm-up, no passes table, no cut-off).
//
//	bench memory <structure> <symbol> <tag> <dir>
//
// Setup, outside the window: main sets runtime.MemProfileRate = 1 (every allocation is profiled), then the events are
// loaded, the book is created and runtime.GC() runs once; a heap profile "before" is written. The window opens and
// closes with a read of the allocation and GC cycle counters. Inside it, the automatic GC cycle counter is read after
// every event; when it went up, a snapshot row is stored: the cycle, the event, the heap goal and live heap,
// and the book's size. After the window, runtime.GC() runs once more, so that the heap profile "after" includes every
// allocation of the window (a heap profile shows the state as of the last finished GC).
//
// Output, all under dir: the run's metrics appended to memory.csv in the same long format as the other modes (warmup
// 0), the snapshot rows appended to memory_series.csv (one row per GC cycle: a series, not metrics), and the two heap
// profiles in profiles/ (overwritten by the next run of the same pair).
//
// The allocation counters (/gc/heap/allocs) are not exact at a given moment: the runtime adds a P's small allocations
// to them only when the P refills or releases its cached span (runtime/mcache.go), so the objects already taken from
// partly used spans are missing. They also count the runtime's own allocations, e.g. new OS threads and goroutines
// (runtime.allocm, runtime.malg), which depend on scheduling. Together they differ by a few hundred objects (~10 kB)
// between identical runs. As every allocation is profiled, the summary also gives, from the profile, the allocations
// whose stack passes through replay.Apply (exactly the replay's own) and through the polling code (should be none).
const (
	memoryMode      = "memory"
	memorySeriesCSV = "memory_series.csv"
	profilesDir     = "profiles"

	// snapshotCapacity is the number of snapshot rows room is made for before the window. More GC cycles than that are
	// counted (snapshot_overflow), not stored: growing the slice would allocate in the window. The room (6.4 MB) is
	// mapped outside the Go heap (see snapshotBuffer), so it does not count as live heap and does not change the GC's
	// pacing.
	snapshotCapacity = 100_000

	memoryArgCount = 4
)

// The runtime/metrics names read by the memory command.
const (
	heapAllocsBytes   = "/gc/heap/allocs:bytes"
	heapAllocsObjects = "/gc/heap/allocs:objects"
	automaticCycles   = "/gc/cycles/automatic:gc-cycles"
	forcedCycles      = "/gc/cycles/forced:gc-cycles"
	heapGoal          = "/gc/heap/goal:bytes"
	heapLive          = "/gc/heap/live:bytes"
)

func memoryUsage() string {
	return "       bench memory <structure> <symbol> <tag> <dir>\n" +
		"  dir        directory of memory.csv, memory_series.csv and profiles/"
}

// memoryConfig is the parsed command line of the memory command.
type memoryConfig struct {
	structure replay.Structure
	symbol    replay.Symbol
	tag       string
	dir       string
}

func parseMemoryArgs(args []string) (memoryConfig, error) {
	if len(args) != memoryArgCount {
		return memoryConfig{}, fmt.Errorf("memory wants %d arguments, got %d\n%s", memoryArgCount, len(args), usage())
	}
	cfg := memoryConfig{tag: args[2], dir: args[3]}
	var err error
	if cfg.structure, err = replay.StructureByName(args[0]); err != nil {
		return memoryConfig{}, err
	}
	if cfg.symbol, err = replay.SymbolByName(args[1]); err != nil {
		return memoryConfig{}, err
	}
	return cfg, nil
}

// gcSnapshot is the state right after the replay noticed a new automatic GC cycle: the cycle counter, the event after
// which it was noticed, the heap goal and live heap as the runtime reports them then, and the book's size.
type gcSnapshot struct {
	cycle            uint64
	event            int
	seq              uint64
	goal, live       uint64
	bids, asks, rest int
}

// memoryResult is what one memory run measured. The counters are differences over the window.
type memoryResult struct {
	events          int
	allocBytes      uint64
	allocObjects    uint64
	automaticCycles uint64
	forcedCycles    uint64
	snapshots       []gcSnapshot
	poll            pollResult
	replayAllocs    allocCount // from the profile: allocations with replay.Apply on the stack
	pollAllocs      allocCount // from the profile: allocations with poller.check on the stack
}

// pollResult is what the polling counted besides the snapshots.
type pollResult struct {
	missedCycles uint64 // cycles that finished between two polls together with another one: no snapshot of their own
	overflow     int    // snapshots not stored because the buffer was full
}

// allocCount is a number of heap allocations and their bytes.
type allocCount struct {
	bytes, objects int64
}

// runMemoryCommand runs the memory command and writes its output.
func runMemoryCommand(startedAt time.Time, args []string) error {
	cfg, err := parseMemoryArgs(args)
	if err != nil {
		return err
	}
	summaryPath, seriesPath := resultsFile(cfg.dir, memoryMode), filepath.Join(cfg.dir, memorySeriesCSV)
	if err = os.MkdirAll(filepath.Join(cfg.dir, profilesDir), 0o755); err != nil {
		return err
	}
	err = errors.Join(checkHeader(summaryPath, csvHeader()), checkHeader(seriesPath, seriesHeader()))
	if err != nil {
		return err
	}
	res, err := runMemory(cfg)
	if err != nil {
		return fmt.Errorf("%s on %s (memory): %w", cfg.symbol.Name, cfg.structure.Name, err)
	}
	run := config{modeName: memoryMode, structure: cfg.structure, symbol: cfg.symbol, tag: cfg.tag}
	if err = appendCSV(summaryPath, csvHeader(), rows(startedAt, run, memoryMetrics(res))); err != nil {
		return err
	}
	if err = appendCSV(seriesPath, seriesHeader(), seriesRows(startedAt, cfg, res)); err != nil {
		return err
	}
	_, err = fmt.Fprintf(os.Stdout,
		"%s on %s (memory): events=%d allocs_bytes=%d allocs_objects=%d automatic_cycles=%d missed_cycles=%d "+
			"snapshots=%d snapshot_overflow=%d\n  checks: forced_cycles_in_window=%d %s, polling_allocs_objects=%d %s\n",
		cfg.symbol.Name, cfg.structure.Name, res.events, res.allocBytes, res.allocObjects, res.automaticCycles,
		res.poll.missedCycles, len(res.snapshots), res.poll.overflow,
		res.forcedCycles, okIfZero(res.forcedCycles), res.pollAllocs.objects, okIfZero(res.pollAllocs.objects))
	return err
}

// runMemory maps the events and the snapshot buffer, both outside the Go heap, measures, and unmaps them.
func runMemory(cfg memoryConfig) (memoryResult, error) {
	events, release, err := replay.LoadEvents(cfg.symbol)
	if err != nil {
		return memoryResult{}, err
	}
	snapshots, freeSnapshots, err := snapshotBuffer(snapshotCapacity)
	if err != nil {
		return memoryResult{}, errors.Join(err, release())
	}
	res, err := measureMemory(cfg, events, snapshots)
	return res, errors.Join(err, freeSnapshots(), release())
}

// measureMemory creates the book, runs the GC once, writes the "before" profile, replays the day in the window and
// writes the "after" profile. snapshots is the empty buffer the snapshot rows are stored in.
func measureMemory(cfg memoryConfig, events []replay.Event, snapshots []gcSnapshot) (memoryResult, error) {
	book := cfg.structure.NewBook()
	res := memoryResult{events: len(events)}
	window := []metrics.Sample{
		{Name: heapAllocsBytes}, {Name: heapAllocsObjects}, {Name: automaticCycles}, {Name: forcedCycles},
	}
	before := make([]uint64, len(window))
	p := &poller{
		cycles:    []metrics.Sample{{Name: automaticCycles}},
		heap:      []metrics.Sample{{Name: heapGoal}, {Name: heapLive}},
		snapshots: snapshots,
	}
	metrics.Read(window) // the first read sets up the runtime's metric tables, which allocates: not in the window
	runtime.GC()
	if err := writeHeapProfile(cfg, "before"); err != nil {
		return memoryResult{}, err
	}

	// The window: nothing here allocates but the replay itself.
	metrics.Read(window)
	for i := range window {
		before[i] = window[i].Value.Uint64()
	}
	p.lastCycle = before[2]
	for i := range events {
		event := &events[i]
		if _, _, err := replay.Apply(book, event, cfg.symbol.Name); err != nil {
			return memoryResult{}, eventError(event, err)
		}
		p.check(i, event, book)
	}
	metrics.Read(window)
	// The window is closed.

	res.allocBytes = window[0].Value.Uint64() - before[0]
	res.allocObjects = window[1].Value.Uint64() - before[1]
	res.automaticCycles = window[2].Value.Uint64() - before[2]
	res.forcedCycles = window[3].Value.Uint64() - before[3]
	res.snapshots = slices.Clone(p.snapshots) // onto the heap, so that the buffer can be unmapped
	res.poll = p.result

	runtime.GC() // after the window: makes the "after" profile include all of its allocations
	err := writeHeapProfile(cfg, "after")
	runtime.KeepAlive(book) // the book is in the "after" profile's in-use heap
	counts := profileAllocs(functionName(replay.Apply), functionName((*poller).check))
	res.replayAllocs, res.pollAllocs = counts[0], counts[1]
	return res, err
}

// poller polls the automatic GC cycle counter after every event and stores a snapshot when it went up. Everything it
// uses is allocated before the window: the samples, and the snapshot buffer (outside the Go heap).
type poller struct {
	cycles, heap []metrics.Sample
	snapshots    []gcSnapshot
	lastCycle    uint64
	result       pollResult
}

// check reads the counter after event i; if one or more cycles finished since the last read, it stores a snapshot.
func (p *poller) check(i int, event *replay.Event, book replay.OrderBook) {
	metrics.Read(p.cycles)
	cycle := p.cycles[0].Value.Uint64()
	if cycle == p.lastCycle {
		return
	}
	p.result.missedCycles += cycle - p.lastCycle - 1
	p.lastCycle = cycle
	if len(p.snapshots) == cap(p.snapshots) {
		p.result.overflow++
		return
	}
	metrics.Read(p.heap)
	bids, asks := book.GetDepth()
	p.snapshots = append(p.snapshots, gcSnapshot{
		cycle: cycle, event: i, seq: event.Seq, goal: p.heap[0].Value.Uint64(), live: p.heap[1].Value.Uint64(),
		bids: bids, asks: asks, rest: book.GetOrdersCount(),
	})
}

// functionName returns the name the runtime gives f in stack traces, e.g. main.(*poller).check.
func functionName(f any) string {
	return runtime.FuncForPC(reflect.ValueOf(f).Pointer()).Name()
}

// profileAllocs returns, for each function, the allocations in the heap profile (as of the last GC) whose stack passes
// through it. With MemProfileRate = 1 every allocation is in the profile, so the counts are exact.
func profileAllocs(functions ...string) []allocCount {
	n, _ := runtime.MemProfile(nil, true)
	var records []runtime.MemProfileRecord
	for {
		records = make([]runtime.MemProfileRecord, n+n/10+1)
		var ok bool
		if n, ok = runtime.MemProfile(records, true); ok {
			records = records[:n]
			break
		}
	}
	counts := make([]allocCount, len(functions))
	for _, r := range records {
		onStack := make([]bool, len(functions))
		frames := runtime.CallersFrames(r.Stack())
		for more := true; more; {
			var frame runtime.Frame
			frame, more = frames.Next()
			for i, f := range functions {
				onStack[i] = onStack[i] || frame.Function == f
			}
		}
		for i := range functions {
			if onStack[i] {
				counts[i].bytes += r.AllocBytes
				counts[i].objects += r.AllocObjects
			}
		}
	}
	return counts
}

// snapshotBuffer returns an empty slice with room for n snapshots in memory mapped outside the Go heap, and the
// function that unmaps it. gcSnapshot holds no pointers, so the GC need not see it.
func snapshotBuffer(n int) ([]gcSnapshot, func() error, error) {
	size := n * int(unsafe.Sizeof(gcSnapshot{}))
	data, err := syscall.Mmap(-1, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		return nil, nil, fmt.Errorf("map the snapshot buffer: %w", err)
	}
	buffer := unsafe.Slice((*gcSnapshot)(unsafe.Pointer(unsafe.SliceData(data))), n)
	return buffer[:0], func() error { return syscall.Munmap(data) }, nil
}

// writeHeapProfile writes the heap profile to dir/profiles/<symbol>_<structure>_<when>.prof.
func writeHeapProfile(cfg memoryConfig, when string) error {
	name := fmt.Sprintf("%s_%s_%s.prof", cfg.symbol.Name, strings.ReplaceAll(cfg.structure.Name, "/", "-"), when)
	f, err := os.Create(filepath.Join(cfg.dir, profilesDir, name))
	if err != nil {
		return err
	}
	return errors.Join(pprof.WriteHeapProfile(f), f.Close())
}

// okIfZero is the result of a check that a count is 0: OK or FAILED.
func okIfZero[T int64 | uint64](count T) string {
	if count == 0 {
		return "OK"
	}
	return "FAILED"
}

// memoryMetrics returns the run's metrics, one CSV row each. gomaxprocs is a setting, not a measurement, but GC work
// depends on it (the GC uses a quarter of the Ps), so the memory mode records it.
func memoryMetrics(res memoryResult) []metric {
	perEvent := func(v uint64) float64 { return float64(v) / float64(res.events) }
	return []metric{
		{name: "gomaxprocs", value: float64(runtime.GOMAXPROCS(0))},
		{name: "events", value: float64(res.events)},
		{name: "allocs_bytes", value: float64(res.allocBytes)},
		{name: "allocs_objects", value: float64(res.allocObjects)},
		{name: "bytes_per_event", value: perEvent(res.allocBytes)},
		{name: "allocs_per_event", value: perEvent(res.allocObjects)},
		{name: "automatic_cycles", value: float64(res.automaticCycles)},
		{name: "forced_cycles_in_window", value: float64(res.forcedCycles)},
		{name: "missed_cycles", value: float64(res.poll.missedCycles)},
		{name: "snapshot_count", value: float64(len(res.snapshots))},
		{name: "snapshot_overflow", value: float64(res.poll.overflow)},
		{name: "replay_allocs_bytes", value: float64(res.replayAllocs.bytes)},
		{name: "replay_allocs_objects", value: float64(res.replayAllocs.objects)},
		{name: "polling_allocs_objects", value: float64(res.pollAllocs.objects)},
	}
}

func seriesHeader() []string {
	return []string{
		startedAtColumn, symbolColumn, structureColumn, "cycle", "event", "seq", "heap_goal_bytes", "heap_live_bytes",
		"bid_levels", "ask_levels", "orders",
	}
}

func seriesRows(startedAt time.Time, cfg memoryConfig, res memoryResult) [][]string {
	rows := make([][]string, 0, len(res.snapshots))
	for _, s := range res.snapshots {
		rows = append(rows, []string{
			startedAt.Format(time.RFC3339Nano), cfg.symbol.Name, cfg.structure.Name, strconv.FormatUint(s.cycle, 10),
			strconv.Itoa(s.event), strconv.FormatUint(s.seq, 10), strconv.FormatUint(s.goal, 10),
			strconv.FormatUint(s.live, 10), strconv.Itoa(s.bids), strconv.Itoa(s.asks), strconv.Itoa(s.rest),
		})
	}
	return rows
}
