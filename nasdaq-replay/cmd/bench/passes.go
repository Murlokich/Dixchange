package main

import "fmt"

// symbolPasses is the number of times one run replays a symbol's day.
type symbolPasses struct {
	symbol string
	passes int
}

// passesOf returns how many times one run replays the symbol's day, each time into a new book. AMZN has 6 to 12 times
// as many measured events (see replay.MeasuredFromSeq) as the other symbols, so they are repeated until a run measures
// roughly as many events as AMZN's single pass. A symbol without an entry is an error: one pass by default would
// quietly measure far fewer events.
func passesOf(symbol string) (int, error) {
	table := []symbolPasses{
		{"AMZN", 1},  // 6.49M events
		{"B", 6},     // 1.08M each, 6.5M
		{"BMNR", 9},  // 0.76M each, 6.8M
		{"NVDQ", 9},  // 0.69M each, 6.2M
		{"IREZ", 12}, // 0.56M each, 6.7M
		{"VYM", 6},   // 1.15M each, 6.9M; tuning only
	}
	for _, entry := range table {
		if entry.symbol == symbol {
			return entry.passes, nil
		}
	}
	return 0, fmt.Errorf("no number of passes for symbol %q: add it to passesOf", symbol)
}
