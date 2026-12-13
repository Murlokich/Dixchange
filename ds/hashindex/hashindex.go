// Package hashindex puts a hash map in front of an ordered map: lookups by key go to the hash map in O(1), and the
// ordered map is used only for what needs order (the smallest and largest key) and kept in step on every change.
//
// The order book uses it to find an existing price level without descending the price-level structure
// (benchmark_ideas.md, idea 4): wrapping a structure gives its "+map" variant, with no change to the book.
package hashindex

import (
	"cmp"

	"github.com/Murlokich/Dixchange/ds"
)

// Map is an ordered map with a hash index: Get reads only the index; Put and Delete change both; Min, Max and Len
// are the ordered map's.
type Map[K cmp.Ordered, V any] struct {
	ordered ds.OrderedMap[K, V]
	index   map[K]V
}

// New wraps ordered, which must be empty, and owns it from now on: every change must go through the wrapper.
func New[K cmp.Ordered, V any](ordered ds.OrderedMap[K, V]) *Map[K, V] {
	return &Map[K, V]{ordered: ordered, index: make(map[K]V)}
}

func (m *Map[K, V]) Len() int {
	return m.ordered.Len()
}

// Get looks the key up in the hash index only.
func (m *Map[K, V]) Get(key K) (V, bool) {
	val, ok := m.index[key]
	return val, ok
}

// Put inserts or replaces the key in both the ordered map and the index.
func (m *Map[K, V]) Put(key K, val V) {
	m.ordered.Put(key, val)
	m.index[key] = val
}

// Delete removes the key from both; false if it wasn't in the map.
func (m *Map[K, V]) Delete(key K) bool {
	if !m.ordered.Delete(key) {
		return false
	}
	delete(m.index, key)
	return true
}

func (m *Map[K, V]) Min() (K, V, bool) {
	return m.ordered.Min()
}

func (m *Map[K, V]) Max() (K, V, bool) {
	return m.ordered.Max()
}
