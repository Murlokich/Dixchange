// Package replay holds the code shared by every run over the Nasdaq input files (validation, counting, benchmarks):
// the input records and how they are loaded, how each feed event is applied to the order book, and the price-level
// structures the book is built on. Each run is its own program under nasdaq-replay/cmd, with its own loop.
package replay

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	// InputDir holds one <SYMBOL>_messages.bin and one <SYMBOL>_bbo.bin per symbol, exported by nasdaq-data/eda.ipynb
	// ("Export for the Go test runner"). It is relative to the repository root: run from there.
	InputDir = "nasdaq-data/data/input"

	// eventSize is the size of one Event record in <SYMBOL>_messages.bin.
	eventSize = 40

	// bboSize is the size of one BBO record in <SYMBOL>_bbo.bin.
	bboSize = 40
)

// EventType is the ITCH message type of a book event: 'A', 'F', 'E', 'C', 'X', 'D' or 'U'.
type EventType byte

// Event is one book event from the messages table. The layout must match the exporter: 40 bytes, little-endian.
type Event struct {
	Seq        uint64    // 0
	Price      int64     // 8: 1/10,000 USD
	OrderID    uint64    // 16
	OldOrderID uint64    // 24: 0 unless the event is a replace (U)
	Size       uint32    // 32
	Type       EventType // 36
	Side       byte      // 37: 'B', 'S' or 'N' (unknown order reference)
}

// BBO is one change of the best bid or offer. The layout must match the exporter: 40 bytes, little-endian.
type BBO struct {
	Seq   uint64 // 0
	BidPx int64  // 8: 1/10,000 USD, 0 if the side is empty
	BidSz uint32 // 16
	BidCt uint32 // 20
	AskPx int64  // 24: 1/10,000 USD, 0 if the side is empty
	AskSz uint32 // 32
	AskCt uint32 // 36
}

// Symbol is one symbol's pair of input files.
type Symbol struct {
	Name         string
	MessagesPath string
	BBOPath      string
}

// Symbols lists the symbols in InputDir, one per <SYMBOL>_messages.bin, in file name order.
func Symbols() ([]Symbol, error) {
	messageFiles, err := filepath.Glob(filepath.Join(InputDir, "*_messages.bin"))
	if err != nil {
		return nil, err
	}
	if len(messageFiles) == 0 {
		return nil, fmt.Errorf("no *_messages.bin files in %s", InputDir)
	}
	symbols := make([]Symbol, 0, len(messageFiles))
	for _, messagesPath := range messageFiles {
		name := strings.TrimSuffix(filepath.Base(messagesPath), "_messages.bin")
		symbols = append(symbols, Symbol{
			Name:         name,
			MessagesPath: messagesPath,
			BBOPath:      filepath.Join(InputDir, name+"_bbo.bin"),
		})
	}
	return symbols, nil
}

// SymbolByName returns the symbol with the given name from Symbols; the error lists the available ones.
func SymbolByName(name string) (Symbol, error) {
	symbols, err := Symbols()
	if err != nil {
		return Symbol{}, err
	}
	names := make([]string, len(symbols))
	for i, s := range symbols {
		if s.Name == name {
			return s, nil
		}
		names[i] = s.Name
	}
	return Symbol{}, fmt.Errorf("no symbol %q in %s (have: %s)", name, InputDir, strings.Join(names, ", "))
}

// LoadEvents maps the symbol's messages file into memory and views it as events. The slice stays valid until release
// is called; release unmaps the file, and touching the slice afterwards crashes the process, so nothing may keep it
// past release.
func LoadEvents(s Symbol) ([]Event, func() error, error) {
	return load[Event](s.MessagesPath, eventSize)
}

// LoadBBO maps the symbol's BBO file into memory and views it as BBO rows, with the same release rule as LoadEvents.
func LoadBBO(s Symbol) ([]BBO, func() error, error) {
	return load[BBO](s.BBOPath, bboSize)
}

// load maps the file and views it as records of T, which must be size bytes like the file's records.
func load[T any](path string, size uintptr) ([]T, func() error, error) {
	if got := unsafe.Sizeof(*new(T)); got != size {
		return nil, nil, fmt.Errorf("%T is %d bytes, %s uses %d", *new(T), got, path, size)
	}
	data, release, err := mapFileToMemory(path)
	if err != nil {
		return nil, nil, err
	}
	recs, err := records[T](data)
	if err != nil {
		return nil, nil, errors.Join(fmt.Errorf("%s: %w", path, err), release())
	}
	return recs, release, nil
}

// mapFileToMemory maps the whole file read-only and private, with the pages faulted in up front (MAP_POPULATE).
// The bytes stay valid until release is called; release unmaps them, and touching them afterwards crashes the
// process, so nothing may keep the slice (or records viewing it) past release.
func mapFileToMemory(path string) ([]byte, func() error, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close() // the mapping keeps its own reference to the file

	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if info.Size() == 0 { // mmap rejects a zero length
		return nil, func() error { return nil }, nil
	}

	data, err := syscall.Mmap(
		int(f.Fd()), 0, int(info.Size()), syscall.PROT_READ, syscall.MAP_PRIVATE|syscall.MAP_POPULATE,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("mmap %s: %w", path, err)
	}
	release := func() error {
		if err := syscall.Munmap(data); err != nil {
			return fmt.Errorf("munmap %s: %w", path, err)
		}
		return nil
	}
	return data, release, nil
}

// records views the mapped bytes as a slice of T without copying. The mapping is page-aligned, so the records are
// aligned for T.
func records[T any](data []byte) ([]T, error) {
	size := int(unsafe.Sizeof(*new(T)))
	if len(data)%size != 0 {
		return nil, fmt.Errorf("file size %d is not a multiple of the record size %d", len(data), size)
	}
	if len(data) == 0 {
		return nil, nil
	}
	return unsafe.Slice((*T)(unsafe.Pointer(&data[0])), len(data)/size), nil
}
