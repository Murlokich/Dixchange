// Package skiplist implements an ordered map as a skip list (Pugh, 1990).
package skiplist

import (
	"cmp"
	"math/rand/v2"
)

type node[K cmp.Ordered, V any] struct {
	key  K
	val  V
	next []*node[K, V] // next[i] is the following node on level i; len is the node's height
}

// SkipList must be created with New; the zero value is not usable.
type SkipList[K cmp.Ordered, V any] struct {
	head   *node[K, V] // sentinel with a tower of maxLevel pointers, holds no key
	tail   *node[K, V] // last node on level 0, nil when empty
	level  int         // number of levels in use
	length int
	asc    bool
	// each extra level of a tower is kept with probability 1/odds; for a power of two the draw
	// is tested with mask (odds-1), like the compiler does for a constant, otherwise with %
	odds uint64
	mask uint64
	pow2 bool
	rng  *rand.PCG
	// predecessors of the key on each level, filled by findPredecessors;
	// kept in the SkipList so Put and Delete don't allocate it
	update []*node[K, V]
}

// minLevelOdds is the smallest usable levelOdds: with 1 every tower would grow to maxLevel.
const minLevelOdds = 2

// New creates an empty skip list. levelOdds sets the probability p = 1/levelOdds with which a
// tower grows by one more level (4: p = 1/4). maxLevel caps the height of the towers: it should
// be about log base levelOdds of the expected number of keys. The seed makes the heights, and so
// the shape of the list, reproducible.
func New[K cmp.Ordered, V any](maxLevel, levelOdds int, seed uint64, asc bool) *SkipList[K, V] {
	if maxLevel < 1 {
		panic("skiplist: maxLevel must be at least 1")
	}
	if levelOdds < minLevelOdds {
		panic("skiplist: levelOdds must be at least 2")
	}
	return &SkipList[K, V]{
		head:   &node[K, V]{next: make([]*node[K, V], maxLevel)},
		asc:    asc,
		odds:   uint64(levelOdds),
		mask:   uint64(levelOdds - 1),
		pow2:   levelOdds&(levelOdds-1) == 0,
		rng:    rand.NewPCG(seed, seed),
		update: make([]*node[K, V], maxLevel),
	}
}

func (s *SkipList[K, V]) Len() int {
	return s.length
}

func (s *SkipList[K, V]) Get(key K) (V, bool) {
	x := s.head
	for i := s.level - 1; i >= 0; i-- {
		for next := x.next[i]; next != nil && s.before(next.key, key); next = x.next[i] {
			x = next
		}
	}
	x = x.next[0]
	if x == nil || x.key != key {
		var zero V
		return zero, false
	}
	return x.val, true
}

// Put inserts the key, or replaces its value if it is already in the list.
func (s *SkipList[K, V]) Put(key K, val V) {
	x := s.findPredecessors(key)
	if x != nil && x.key == key {
		x.val = val
		return
	}

	height := s.randomHeight()
	for i := s.level; i < height; i++ {
		s.update[i] = s.head
	}
	s.level = max(s.level, height)

	n := &node[K, V]{key: key, val: val, next: make([]*node[K, V], height)}
	for i := range height {
		n.next[i] = s.update[i].next[i]
		s.update[i].next[i] = n
	}
	if n.next[0] == nil {
		s.tail = n
	}
	s.length++
}

// Delete removes the key; false if it wasn't in the list.
func (s *SkipList[K, V]) Delete(key K) bool {
	x := s.findPredecessors(key)
	if x == nil || x.key != key {
		return false
	}

	// on every level of x's tower its predecessor is the one found by the search
	for i := range x.next {
		s.update[i].next[i] = x.next[i]
	}
	if s.tail == x {
		s.tail = s.update[0]
		if s.tail == s.head {
			s.tail = nil
		}
	}
	for s.level > 0 && s.head.next[s.level-1] == nil {
		s.level--
	}
	s.length--
	return true
}

// Min returns the smallest key and its value; false if the list is empty.
func (s *SkipList[K, V]) Min() (K, V, bool) {
	if s.asc {
		return entry(s.head.next[0])
	}
	return entry(s.tail)
}

// Max returns the largest key and its value; false if the list is empty.
func (s *SkipList[K, V]) Max() (K, V, bool) {
	if s.asc {
		return entry(s.tail)
	}
	return entry(s.head.next[0])
}

// findPredecessors fills s.update with the last node before key on each level in use and
// returns the first node not before key (nil if there is none).
func (s *SkipList[K, V]) findPredecessors(key K) *node[K, V] {
	x := s.head
	for i := s.level - 1; i >= 0; i-- {
		for next := x.next[i]; next != nil && s.before(next.key, key); next = x.next[i] {
			x = next
		}
		s.update[i] = x
	}
	return x.next[0]
}

// before reports whether a comes before b in the order of the list.
func (s *SkipList[K, V]) before(a, b K) bool {
	if s.asc {
		return a < b
	}
	return a > b
}

// randomHeight draws a tower height: every node gets one level, and each further level is
// added with probability 1/odds, until the first miss or maxLevel.
func (s *SkipList[K, V]) randomHeight() int {
	height := 1
	for height < len(s.head.next) && s.levelUp() {
		height++
	}
	return height
}

// levelUp reports, with probability 1/odds, whether a tower grows by one more level. pow2 is
// fixed per list, so the branch is always predicted: power-of-two odds cost an AND, as with a
// constant, and give the same towers as r%odds == 0.
func (s *SkipList[K, V]) levelUp() bool {
	r := s.rng.Uint64()
	if s.pow2 {
		return r&s.mask == 0
	}
	return r%s.odds == 0
}

func entry[K cmp.Ordered, V any](n *node[K, V]) (K, V, bool) {
	if n == nil {
		var key K
		var val V
		return key, val, false
	}
	return n.key, n.val, true
}
