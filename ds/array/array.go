// Package array implements an ordered map over int64 keys in fixed ranges as an array with one
// slot per tick: a key's slot is computed from the key, and a bitset over the slots marks which
// ones are occupied. The keys are given as segments, each with its own tick (e.g. a price grid
// with finer steps below $1 than above).
package array

import (
	"fmt"
	"math/bits"
)

const wordBits = 64

// Segment is a range of keys with its own tick: the keys MinKey, MinKey+Tick, ..., MaxKey.
type Segment struct {
	MinKey int64
	MaxKey int64
	Tick   int64
}

// segment is a Segment with the slots it occupies in the array: [base, end).
type segment struct {
	Segment
	base int
	end  int
}

// Array must be created with New; the zero value is not usable.
type Array[V any] struct {
	// in ascending key order, so a higher slot always holds a higher key
	segments []segment
	slots    []V
	// occupied slots: bit i%wordBits of set[i/wordBits] is 1 when slots[i] holds a value
	set    []uint64
	length int
	first  int // slot of the smallest key, -1 when empty
	last   int // slot of the largest key, -1 when empty
}

// New creates an empty array for the keys of the given segments. There must be at least one
// segment, each must end on its tick, and they must be in ascending order without overlapping:
// every segment starts above the end of the one before it. Keys between segments are allowed
// to be missing. New panics on invalid segments. Keys that are on no segment's grid are
// rejected: Put panics on them, Get and Delete report them as missing.
func New[V any](segments ...Segment) *Array[V] {
	if len(segments) == 0 {
		panic("array: no segments")
	}
	a := &Array[V]{segments: make([]segment, 0, len(segments)), first: -1, last: -1}
	size := 0
	for i, s := range segments {
		if s.Tick <= 0 || s.MinKey > s.MaxKey || (s.MaxKey-s.MinKey)%s.Tick != 0 {
			panic(fmt.Sprintf("array: invalid segment [%v, %v] with tick %v", s.MinKey, s.MaxKey, s.Tick))
		}
		if i > 0 && s.MinKey <= segments[i-1].MaxKey {
			panic(fmt.Sprintf("array: segment [%v, %v] does not start above the end of the one before it (%v)",
				s.MinKey, s.MaxKey, segments[i-1].MaxKey))
		}
		end := size + int((s.MaxKey-s.MinKey)/s.Tick) + 1
		a.segments = append(a.segments, segment{Segment: s, base: size, end: end})
		size = end
	}
	a.slots = make([]V, size)
	a.set = make([]uint64, (size+wordBits-1)/wordBits)
	return a
}

func (a *Array[V]) Len() int {
	return a.length
}

func (a *Array[V]) Get(key int64) (V, bool) {
	i, ok := a.slot(key)
	if !ok || !a.occupied(i) {
		var zero V
		return zero, false
	}
	return a.slots[i], true
}

// Put inserts the key, or replaces its value if it is already in the array. It panics if the
// key is outside the range or not on a tick.
func (a *Array[V]) Put(key int64, val V) {
	i, ok := a.slot(key)
	if !ok {
		panic(fmt.Sprintf("array: key %v is not on the grid of any segment", key))
	}
	a.slots[i] = val
	if a.occupied(i) {
		return
	}

	a.set[i/wordBits] |= 1 << (i % wordBits)
	a.length++
	if a.length == 1 {
		a.first, a.last = i, i
		return
	}
	a.first = min(a.first, i)
	a.last = max(a.last, i)
}

// Delete removes the key; false if it wasn't in the array.
func (a *Array[V]) Delete(key int64) bool {
	i, ok := a.slot(key)
	if !ok || !a.occupied(i) {
		return false
	}

	var zero V
	a.slots[i] = zero
	a.set[i/wordBits] &^= 1 << (i % wordBits)
	a.length--
	if a.length == 0 {
		a.first, a.last = -1, -1
		return true
	}
	if i == a.first {
		a.first = a.nextOccupied(i + 1)
	}
	if i == a.last {
		a.last = a.prevOccupied(i - 1)
	}
	return true
}

// Min returns the smallest key and its value; false if the array is empty.
func (a *Array[V]) Min() (int64, V, bool) {
	return a.entry(a.first)
}

// Max returns the largest key and its value; false if the array is empty.
func (a *Array[V]) Max() (int64, V, bool) {
	return a.entry(a.last)
}

// slot returns the index of key's slot; false if the key is on no segment's grid. The segments
// are scanned linearly: there are only a few, so this is cheaper than a binary search.
func (a *Array[V]) slot(key int64) (int, bool) {
	for i := range a.segments {
		s := &a.segments[i]
		if key > s.MaxKey {
			continue
		}
		// the segments are ascending, so a key below this one is below or between segments
		if key < s.MinKey {
			return 0, false
		}
		offset := key - s.MinKey
		if offset%s.Tick != 0 {
			return 0, false
		}
		return s.base + int(offset/s.Tick), true
	}
	return 0, false
}

func (a *Array[V]) occupied(i int) bool {
	return a.set[i/wordBits]&(1<<(i%wordBits)) != 0
}

// nextOccupied returns the first occupied slot at index i or above, -1 if there is none.
// It checks a whole word of the bitset at a time.
func (a *Array[V]) nextOccupied(i int) int {
	w := i / wordBits
	if w >= len(a.set) {
		return -1
	}
	word := a.set[w] & (^uint64(0) << (i % wordBits)) // drop the slots below i
	for word == 0 {
		w++
		if w == len(a.set) {
			return -1
		}
		word = a.set[w]
	}
	return w*wordBits + bits.TrailingZeros64(word)
}

// prevOccupied returns the last occupied slot at index i or below, -1 if there is none.
// It checks a whole word of the bitset at a time.
func (a *Array[V]) prevOccupied(i int) int {
	if i < 0 {
		return -1
	}
	w := i / wordBits
	word := a.set[w] & (^uint64(0) >> (wordBits - 1 - i%wordBits)) // drop the slots above i
	for word == 0 {
		w--
		if w < 0 {
			return -1
		}
		word = a.set[w]
	}
	return w*wordBits + wordBits - 1 - bits.LeadingZeros64(word)
}

// entry returns the key and value of slot i; false if i is -1 (no slot).
func (a *Array[V]) entry(i int) (int64, V, bool) {
	if i < 0 {
		var zero V
		return 0, zero, false
	}
	return a.key(i), a.slots[i], true
}

// key returns the key of slot i, the inverse of slot.
func (a *Array[V]) key(i int) int64 {
	for j := range a.segments {
		s := &a.segments[j]
		if i < s.end {
			return s.MinKey + int64(i-s.base)*s.Tick
		}
	}
	panic(fmt.Sprintf("array: slot %d is outside the array", i))
}
