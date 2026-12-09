// Command bench measures one replay of one symbol's events (see replay.InputDir) on one price-level structure, in one
// of several modes (see modes.go). All five arguments are required:
//
//	bench <mode> <structure> <symbol> <warmup> <out.csv>
//	bench throughput rbtree AMZN 1 results.csv
//
// bench list <set> prints the names of a set of structures, one per line, for scripts: regular (replay.Structures,
// the benchmarked ones) or tuning (replay.TuningStructures, the parameter grid).
//
// Every mode runs the same way: warmup replays first, each into a new book and through the mode itself, their results
// thrown away; then a new book, a garbage collection that also returns the freed memory to the OS
// (debug.FreeOSMemory), and one measured replay. The mode owns the measured replay: its
// loop and what it measures around or inside it. Nothing is checked: the events are applied with replay.Apply and the
// trades are ignored (validation is cmd/validate); an error from Apply ends the run. The whole file is replayed, from
// its first event.
//
// The result is appended to the CSV file given as the last argument, in long format (see output.go). Run it from the
// repository root: make bench-replay. Build it with go build (not go run) so that the binary carries the commit it was
// built from.
package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Murlokich/Dixchange/nasdaq-replay/replay"
)

func main() {
	log.SetFlags(0)
	startedAt := time.Now().UTC()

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
	results, err := bench(cfg)
	if err != nil {
		log.Fatalf("%s on %s (%s): %v", cfg.symbol.Name, cfg.structure.Name, cfg.modeName, err)
	}
	if err := appendCSV(cfg.out, rows(startedAt, cfg, results)); err != nil {
		log.Fatal(err)
	}
	if _, err := io.WriteString(os.Stdout, summary(cfg, results)); err != nil {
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
	out       string
}

// usage returns the command line, printed with every argument error.
func usage() string {
	return "usage: bench <mode> <structure> <symbol> <warmup> <out.csv>\n" +
		"       bench list regular|tuning\n" +
		"  mode       what is measured: " + strings.Join(modeNames(), ", ") + "\n" +
		"  structure  price-level structure, e.g. rbtree\n" +
		"  symbol     symbol, e.g. AMZN\n" +
		"  warmup     number of replays before the measured one, e.g. 1\n" +
		"  out.csv    CSV file the result rows are appended to"
}

// parseArgs parses the five arguments, all required: mode, structure, symbol, warm-up count and output file.
func parseArgs(args []string) (config, error) {
	const argCount = 5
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

	cfg := config{modeName: args[0], mode: m, warmup: warmup, out: args[4]}
	if cfg.structure, err = replay.StructureByName(args[1]); err != nil {
		return config{}, err
	}
	if cfg.symbol, err = replay.SymbolByName(args[2]); err != nil {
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
	case "tuning":
		structures = replay.TuningStructures()
	default:
		return fmt.Errorf("no structure set %q (have: regular, tuning)\n%s", set, usage())
	}
	var b strings.Builder
	for _, s := range structures {
		b.WriteString(s.Name + "\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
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

// bench loads the symbol's events, runs the warm-up replays and the measured one.
func bench(cfg config) ([]metric, error) {
	events, release, err := replay.LoadEvents(cfg.symbol)
	if err != nil {
		return nil, err
	}
	results, err := benchEvents(cfg, events)
	return results, errors.Join(err, release())
}

// benchEvents runs the warm-up replays through the mode, then the measured one. Each replay gets a new book; the
// measured one is built before debug.FreeOSMemory, which collects the warm-up books' garbage and returns the freed
// memory to the OS before the measurement starts. A plain runtime.GC leaves that return to the runtime's background
// scavenger, which then runs during the measured replay: with the array's ~320 MB per book that slowed the measured
// replay by up to ~50% (IREZ, 7 Dec 2026).
func benchEvents(cfg config, events []replay.Event) ([]metric, error) {
	for i := range cfg.warmup {
		if _, err := cfg.mode(cfg.structure.NewBook(), events, cfg.symbol.Name); err != nil {
			return nil, fmt.Errorf("warm-up replay %d: %w", i+1, err)
		}
	}
	book := cfg.structure.NewBook()
	debug.FreeOSMemory()
	results, err := cfg.mode(book, events, cfg.symbol.Name)
	if err != nil {
		return nil, fmt.Errorf("measured replay: %w", err)
	}
	return results, nil
}

// summary is the one-line report printed after a run: the configuration and every metric.
func summary(cfg config, results []metric) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s on %s (%s):", cfg.symbol.Name, cfg.structure.Name, cfg.modeName)
	for _, m := range results {
		fmt.Fprintf(&b, " %s=%s", m.name, formatValue(m.value))
	}
	b.WriteString("\n")
	return b.String()
}
