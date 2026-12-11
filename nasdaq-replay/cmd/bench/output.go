package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Columns every output file has: the process start (the run's key), the symbol and the structure.
const (
	startedAtColumn = "started_at"
	symbolColumn    = "symbol"
	structureColumn = "structure"
)

// csvHeader is the header of the output file. The file is in long format: one row per metric, all rows of a run sharing
// its started_at (the process start, UTC), which is the run's key. run is the mode. gogc is the GC setting the process
// ran with (GOGC environment variable): a percentage, or "off". tag is the user's description of the run, often empty.
func csvHeader() []string {
	return []string{
		startedAtColumn, "commit", "go", "gogc", symbolColumn, structureColumn, "warmup", "run", "tag", "metric", "value",
	}
}

// resultsFile returns the CSV file of a mode in the results directory: <dir>/<mode>.csv.
func resultsFile(dir, mode string) string {
	return filepath.Join(dir, mode+".csv")
}

// rows returns the run's CSV rows, one per metric.
func rows(startedAt time.Time, cfg config, metrics []metric) [][]string {
	prefix := []string{
		startedAt.Format(time.RFC3339Nano), commit(), runtime.Version(), gogc(),
		cfg.symbol.Name, cfg.structure.Name, strconv.Itoa(cfg.warmup), cfg.modeName, cfg.tag,
	}
	out := make([][]string, 0, len(metrics))
	for _, m := range metrics {
		out = append(out, append(append([]string{}, prefix...), m.name, formatValue(m.value)))
	}
	return out
}

// formatMetrics writes the metrics as name=value pairs on one line, for the printed summary.
func formatMetrics(metrics []metric) string {
	pairs := make([]string, 0, len(metrics))
	for _, m := range metrics {
		pairs = append(pairs, m.name+"="+formatValue(m.value))
	}
	return strings.Join(pairs, " ")
}

// formatValue writes a metric value with as many digits as it needs: counts and nanoseconds come out as integers.
func formatValue(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// gogc returns the GC percentage the process runs with, or "off". It reads the setting by setting it and restoring it,
// so it reflects the GOGC environment variable (100 if unset).
func gogc() string {
	percent := debug.SetGCPercent(100) //nolint:mnd // any value: it is restored on the next line
	debug.SetGCPercent(percent)
	if percent < 0 {
		return "off"
	}
	return strconv.Itoa(percent)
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

// checkHeader fails if the file already has rows under another header than want (csvHeader, or the memory command's
// headers), e.g. from an older version of bench: appending to it would mix rows with different columns. A missing or
// empty file is fine. It runs before the benchmark, so that no run is measured and then lost.
func checkHeader(path string, want []string) error {
	f, err := os.Open(path) //nolint:gosec // the results directory is the user's command-line argument
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	header, err := csv.NewReader(f).Read()
	if err = errors.Join(err, f.Close()); errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if !slices.Equal(header, want) {
		return fmt.Errorf("%s has other columns than this version of bench writes:\n  file:  %s\n  bench: %s\n"+
			"use another file or clear this one", path, strings.Join(header, ","), strings.Join(want, ","))
	}
	return nil
}

// appendCSV appends the rows to the file, creating it and its directory if needed, with the header first if the file is
// empty.
func appendCSV(path string, header []string, rows [][]string) error {
	//nolint:gosec // the results directory is the user's command-line argument
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	//nolint:gosec // the results directory is the user's command-line argument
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
		if err := w.Write(header); err != nil {
			return errors.Join(err, f.Close())
		}
	}
	if err := w.WriteAll(rows); err != nil {
		return errors.Join(err, f.Close())
	}
	return f.Close()
}
