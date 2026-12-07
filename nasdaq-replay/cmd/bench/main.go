// Command bench times one replay of one symbol's events (see replay.InputDir) on one price-level structure. All four
// arguments are required. It runs warmup untimed replays first, each into a new book, then collects garbage and times
// one more replay into a new book. Nothing is checked or counted: the events are applied with replay.Apply and the
// trades are ignored (validation is cmd/validate); an error from Apply ends the run. The whole file is timed, from its
// first event.
//
// The result is appended to the CSV file given as the last argument, in long format: one row per metric, all rows of
// a run sharing its started_at. The header is written only if the file is new or empty.
//
//	bench <structure> <symbol> <warmup> <out.csv>
//	bench rbtree AMZN 1 results.csv
//
// Run it from the repository root: make bench-replay. Build it with go build (not go run) so that the binary carries
// the commit it was built from.
package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/Murlokich/Dixchange/nasdaq-replay/replay"
)

// runType is the run column of every row this program writes: total time only, no per-operation timing.
const runType = "clean"

func main() {
	log.SetFlags(0)
	startedAt := time.Now().UTC()

	cfg, err := parseArgs(os.Args[1:])
	if err != nil {
		log.Fatal(err)
	}
	res, err := bench(cfg)
	if err != nil {
		log.Fatalf("%s on %s: %v", cfg.symbol.Name, cfg.structure.Name, err)
	}
	if err := appendCSV(cfg.out, rows(startedAt, cfg, res)); err != nil {
		log.Fatal(err)
	}
	summary := fmt.Sprintf("%s on %s: %d events in %s (%.1f ns/event)\n",
		cfg.symbol.Name, cfg.structure.Name, res.events, res.elapsed, res.nsPerEvent())
	if _, err := io.WriteString(os.Stdout, summary); err != nil {
		log.Fatal(err)
	}
}

// config is the parsed command line.
type config struct {
	structure replay.Structure
	symbol    replay.Symbol
	warmup    int
	out       string
}

// usage is the command line, printed with every argument error.
const usage = "usage: bench <structure> <symbol> <warmup> <out.csv>\n" +
	"  structure  price-level structure, e.g. rbtree\n" +
	"  symbol     symbol, e.g. AMZN\n" +
	"  warmup     number of untimed replays before the timed one, e.g. 1\n" +
	"  out.csv    CSV file the result rows are appended to"

// parseArgs parses the four arguments, all required: structure, symbol, warm-up count and output file.
func parseArgs(args []string) (config, error) {
	const argCount = 4
	if len(args) != argCount {
		return config{}, fmt.Errorf("want %d arguments, got %d\n%s", argCount, len(args), usage)
	}
	warmup, err := strconv.Atoi(args[2])
	if err != nil || warmup < 0 {
		return config{}, fmt.Errorf("warmup must be a non-negative integer, got %q\n%s", args[2], usage)
	}

	cfg := config{warmup: warmup, out: args[3]}
	if cfg.structure, err = replay.StructureByName(args[0]); err != nil {
		return config{}, err
	}
	if cfg.symbol, err = replay.SymbolByName(args[1]); err != nil {
		return config{}, err
	}
	return cfg, nil
}

// result is the timed replay: how many events it applied and how long it took.
type result struct {
	events  int
	elapsed time.Duration
}

func (r result) nsPerEvent() float64 {
	return float64(r.elapsed.Nanoseconds()) / float64(r.events)
}

// bench loads the symbol's events, runs the warm-up replays and times one replay. Each replay gets a new book; the
// timed one is built before the garbage collection, so neither its construction nor the warm-up books' garbage is
// timed.
func bench(cfg config) (result, error) {
	events, release, err := replay.LoadEvents(cfg.symbol)
	if err != nil {
		return result{}, err
	}
	res, err := benchEvents(cfg, events)
	return res, errors.Join(err, release())
}

func benchEvents(cfg config, events []replay.Event) (result, error) {
	for i := range cfg.warmup {
		if err := replayAll(cfg.structure.NewBook(), events, cfg.symbol.Name); err != nil {
			return result{}, fmt.Errorf("warm-up replay %d: %w", i+1, err)
		}
	}

	book := cfg.structure.NewBook()
	runtime.GC()
	start := time.Now()
	err := replayAll(book, events, cfg.symbol.Name)
	elapsed := time.Since(start)
	if err != nil {
		return result{}, fmt.Errorf("timed replay: %w", err)
	}
	return result{events: len(events), elapsed: elapsed}, nil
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

// csvHeader is the header of the output file.
func csvHeader() []string {
	return []string{"started_at", "commit", "go", "symbol", "structure", "warmup", "run", "metric", "value"}
}

// rows returns the run's CSV rows, one per metric.
func rows(startedAt time.Time, cfg config, res result) [][]string {
	prefix := []string{
		startedAt.Format(time.RFC3339Nano), commit(), runtime.Version(),
		cfg.symbol.Name, cfg.structure.Name, strconv.Itoa(cfg.warmup), runType,
	}
	metrics := [][2]string{
		{"events", strconv.Itoa(res.events)},
		{"total_ns", strconv.FormatInt(res.elapsed.Nanoseconds(), 10)},
		{"ns_per_event", strconv.FormatFloat(res.nsPerEvent(), 'f', 3, 64)},
	}
	out := make([][]string, 0, len(metrics))
	for _, m := range metrics {
		out = append(out, append(append([]string{}, prefix...), m[0], m[1]))
	}
	return out
}

// commit returns the commit the binary was built from, with a -dirty suffix if the tree had uncommitted changes, or
// "unknown" if the binary carries none (go run, or a build outside the repository).
func commit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	revision, modified := "", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if revision == "" {
		return "unknown"
	}
	if modified {
		return revision + "-dirty"
	}
	return revision
}

// appendCSV appends the rows to the file, creating it if needed, with the header first if the file is empty.
func appendCSV(path string, rows [][]string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return errors.Join(err, f.Close())
	}
	w := csv.NewWriter(f)
	if info.Size() == 0 {
		if err := w.Write(csvHeader()); err != nil {
			return errors.Join(err, f.Close())
		}
	}
	if err := w.WriteAll(rows); err != nil {
		return errors.Join(err, f.Close())
	}
	return f.Close()
}
