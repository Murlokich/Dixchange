// Package googlebtree adapts github.com/google/btree to ds.OrderedMap. It is the library baseline the structures
// written in ds are compared with.
package googlebtree

import (
	"cmp"

	"github.com/google/btree"
)

type item[K cmp.Ordered, V any] struct {
	key K
	val V
}

// BTree must be created with New; the zero value is not usable.
type BTree[K cmp.Ordered, V any] struct {
	tree *btree.BTreeG[item[K, V]]
}

// New creates an empty B-tree. degree is google/btree's degree: every node except the root holds between degree-1
// and 2*degree-1 items. The library compares items through a func value, so every comparison is an indirect call.
func New[K cmp.Ordered, V any](degree int) *BTree[K, V] {
	return &BTree[K, V]{tree: btree.NewG(degree, func(a, b item[K, V]) bool { return a.key < b.key })}
}

func (t *BTree[K, V]) Len() int {
	return t.tree.Len()
}

func (t *BTree[K, V]) Get(key K) (V, bool) {
	it, ok := t.tree.Get(item[K, V]{key: key})
	return it.val, ok
}

// Put inserts the key, or replaces its value if it is already in the tree.
func (t *BTree[K, V]) Put(key K, val V) {
	t.tree.ReplaceOrInsert(item[K, V]{key: key, val: val})
}

// Delete removes the key; false if it wasn't in the tree.
func (t *BTree[K, V]) Delete(key K) bool {
	_, ok := t.tree.Delete(item[K, V]{key: key})
	return ok
}

// Min returns the smallest key and its value; false if the tree is empty.
func (t *BTree[K, V]) Min() (K, V, bool) {
	it, ok := t.tree.Min()
	return it.key, it.val, ok
}

// Max returns the largest key and its value; false if the tree is empty.
func (t *BTree[K, V]) Max() (K, V, bool) {
	it, ok := t.tree.Max()
	return it.key, it.val, ok
}
