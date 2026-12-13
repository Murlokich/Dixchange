// Command bench measures the replay of one symbol's events (see replay.InputDir) on one price-level structure, in one
// of two modes: throughput (throughput.go) or latency (latency.go). All six arguments are required:
//
//	bench <mode> <structure> <symbol> <warmup> <tag> <dir>
//	bench throughput rbtree AMZN 1 "first try" nasdaq-replay/results/final
//
// The tag is free text that says what the run was for; it is only written to the CSV, to filter runs by. It may be "".
//
// bench memory <structure> <symbol> <tag> <dir> measures memory instead: one pass, nothing timed (see memory.go). It
// does not use the modes or their arguments, but writes its result the same way.
//
// bench list <set> prints the names of a set of structures, one per line, for scripts: regular (replay.Structures,
// the benchmarked ones), levelmap (replay.LevelMapStructures, the same with a price -> level hash map, "+map") or
// tuning (replay.TuningStructures, the parameter grid).
//
// Every mode runs the same way: warmup replays first, through the mode itself, their results thrown away; then the
// measured passes. A pass is one replay of the symbol's day into a new book; the number of passes is fixed per symbol
// (see passesOf), so that every run measures roughly the same number of events. Outside the measurement, each pass
// first applies the events up to replay.MeasuredFromSeq to its new book (AMZN's first 10%, none for the other symbols),
// built on the previous book's memory after a GC collected it (see openingBook). The mode owns the
// measured replays: its loop and what it measures around or inside it. Nothing is checked: the events are applied with
// replay.Apply and the trades are ignored (validation is cmd/validate); an error from Apply ends the run.
//
// The result is appended to <dir>/<mode>.csv (throughput.csv, latency.csv, memory.csv): every mode has its own file,
// all in the same long format (see output.go). Run it from the repository root: make bench-replay. Build it with go
// build (not go run) so that the binary carries the commit it was built from.
package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Murlokich/Dixchange/nasdaq-replay/replay"
)

func main() {
	// The memory command profiles every allocation. The rate is set first, before anything is allocated, and only
	// there: profiling slows the other modes down.
	memoryCommand := len(os.Args) > 1 && os.Args[1] == "memory"
	if memoryCommand {
		runtime.MemProfileRate = 1 //nolint:reassign // the documented way to set the rate, as early as possible
	}
	log.SetFlags(0)
	startedAt := time.Now().UTC()

	if memoryCommand {
		if err := runMemoryCommand(startedAt, os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}

	if len(os.Args) == 3 && os.Args[1] == "list" {
		if err := listStructures(os.Stdout, os.Args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	cfg, err := parseArgs(os.Args[1:])
	if err != nil {
		log.Fatal(err)
	}
	if err = checkHeader(cfg.out(), csvHeader()); err != nil {
		log.Fatal(err)
	}
	res, err := bench(cfg)
	if err != nil {
		log.Fatalf("%s on %s (%s): %v", cfg.symbol.Name, cfg.structure.Name, cfg.modeName, err)
	}
	if err = appendCSV(cfg.out(), csvHeader(), rows(startedAt, cfg, res.metrics)); err != nil {
		log.Fatal(err)
	}
	_, err = fmt.Fprintf(os.Stdout, "%s on %s (%s): %s\n", cfg.symbol.Name, cfg.structure.Name, cfg.modeName, res.summary)
	if err != nil {
		log.Fatal(err)
	}
}

// config is the parsed command line.
type config struct {
	modeName  string
	mode      mode
	structure replay.Structure
	symbol    replay.Symbol
	warmup    int
	passes    int    // measured replays, see passesOf
	tag       string // free text from the user, see csvHeader
	dir       string // the results directory, see out
}

// out is the run's CSV file: one per mode, in the results directory.
func (c config) out() string {
	return resultsFile(c.dir, c.modeName)
}

// usage returns the command line, printed with every argument error.
func usage() string {
	return "usage: bench <mode> <structure> <symbol> <warmup> <tag> <dir>\n" +
		memoryUsage() + "\n" +
		"       bench list regular|levelmap|tuning\n" +
		"  mode       what is measured: " + strings.Join(modeNames(), ", ") + "\n" +
		"  structure  price-level structure, e.g. rbtree\n" +
		"  symbol     symbol, e.g. AMZN\n" +
		"  warmup     number of replays before the measured ones, e.g. 1\n" +
		"  tag        free text describing the run, for the CSV; may be \"\"\n" +
		"  dir        results directory: the rows are appended to <dir>/<mode>.csv"
}

// parseArgs parses the six arguments, all required: mode, structure, symbol, warm-up count, tag (may be empty) and
// results directory.
func parseArgs(args []string) (config, error) {
	const argCount = 6
	if len(args) != argCount {
		return config{}, fmt.Errorf("want %d arguments, got %d\n%s", argCount, len(args), usage())
	}
	m, ok := modes()[args[0]]
	if !ok {
		return config{}, fmt.Errorf("no mode %q (have: %s)", args[0], strings.Join(modeNames(), ", "))
	}
	warmup, err := strconv.Atoi(args[3])
	if err != nil || warmup < 0 {
		return config{}, fmt.Errorf("warmup must be a non-negative integer, got %q\n%s", args[3], usage())
	}

	cfg := config{modeName: args[0], mode: m, warmup: warmup, tag: args[4], dir: args[5]}
	if cfg.structure, err = replay.StructureByName(args[1]); err != nil {
		return config{}, err
	}
	if cfg.symbol, err = replay.SymbolByName(args[2]); err != nil {
		return config{}, err
	}
	if cfg.passes, err = passesOf(cfg.symbol.Name); err != nil {
		return config{}, err
	}
	return cfg, nil
}

// listStructures writes the names of the structure set, one per line.
func listStructures(w io.Writer, set string) error {
	var structures []replay.Structure
	switch set {
	case "regular":
		structures = replay.Structures()
	case "levelmap":
		structures = replay.LevelMapStructures()
	case "tuning":
		structures = replay.TuningStructures()
	default:
		return fmt.Errorf("no structure set %q (have: regular, levelmap, tuning)\n%s", set, usage())
	}
	var b strings.Builder
	for _, s := range structures {
		b.WriteString(s.Name + "\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// bench loads the symbol's events, runs the warm-up replays and the measured passes.
func bench(cfg config) (result, error) {
	events, release, err := replay.LoadEvents(cfg.symbol)
	if err != nil {
		return result{}, err
	}
	res, err := benchEvents(cfg, events)
	return res, errors.Join(err, release())
}

// benchEvents runs the warm-up replays through the mode, then the measured passes. The mode gets only the measured
// events; the ones before them (AMZN only, see replay.MeasuredFromSeq) are applied by newBook.
func benchEvents(cfg config, events []replay.Event) (result, error) {
	measuredFrom := replay.MeasuredFromSeq(cfg.symbol.Name)
	first := 0
	for first < len(events) && events[first].Seq <= measuredFrom {
		first++
	}
	before, measured := events[:first], events[first:]
	newBook := func() (replay.OrderBook, error) { return openingBook(cfg.structure, before, cfg.symbol.Name) }
	if cfg.warmup > 0 {
		if _, err := cfg.mode(newBook, cfg.warmup, measured, cfg.symbol.Name); err != nil {
			return result{}, fmt.Errorf("warm-up: %w", err)
		}
	}
	res, err := cfg.mode(newBook, cfg.passes, measured, cfg.symbol.Name)
	if err != nil {
		return result{}, fmt.Errorf("measured replay: %w", err)
	}
	return res, nil
}

// openingBook creates a book and applies the events before the measured ones to it. A GC first collects the previous
// replay's book, so the new book is built on that freed memory, which the process still holds and has already
// touched; a second GC collects the garbage of the events just applied. So every replay starts from the same heap,
// its book just before the measured events, and its memory is already in RAM: only the warm-up replay pays the page
// faults of touching it the first time, as a real engine would once at startup. Returning the freed memory to the OS
// instead (debug.FreeOSMemory, used until 13 Dec 2026) made every pass fault the array's ~320 MB in again inside the
// measured window: IREZ on the array 76k instead of 3.3k faults, p99.9 ~2,250 instead of ~480 ns, ~10% slower.
func openingBook(structure replay.Structure, before []replay.Event, symbol string) (replay.OrderBook, error) {
	runtime.GC()
	book := structure.NewBook()
	if err := replayAll(book, before, symbol); err != nil {
		return nil, fmt.Errorf("before the measured events: %w", err)
	}
	runtime.GC()
	return book, nil
}
