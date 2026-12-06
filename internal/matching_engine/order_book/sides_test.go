package orderbook

import (
	"testing"

	"github.com/Murlokich/Dixchange/ds/googlebtree"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestSide(bestIsMax bool) *bookSide {
	return &bookSide{levels: googlebtree.New[int64, *PriceLevel](testDegree), bestIsMax: bestIsMax}
}

// assertBest checks the cached best level and that it agrees with the structure's own Min or Max.
func assertBest(t *testing.T, s *bookSide, wantPrice int64, wantLevel *PriceLevel) {
	t.Helper()
	price, level, ok := s.best()
	require.True(t, ok, "side is empty")
	assert.Equal(t, wantPrice, price)
	assert.Same(t, wantLevel, level)

	var structPrice int64
	var structLevel *PriceLevel
	if s.bestIsMax {
		structPrice, structLevel, _ = s.levels.Max()
	} else {
		structPrice, structLevel, _ = s.levels.Min()
	}
	assert.Equal(t, structPrice, price, "cache and structure disagree")
	assert.Same(t, structLevel, level, "cache and structure disagree")
}

func assertEmpty(t *testing.T, s *bookSide) {
	t.Helper()
	price, level, ok := s.best()
	assert.False(t, ok)
	assert.Zero(t, price)
	assert.Nil(t, level)
	assert.Zero(t, s.levels.Len())
}

func TestBookSide_EmptyHasNoBest(t *testing.T) {
	assertEmpty(t, newTestSide(false))
	assertEmpty(t, newTestSide(true))
}

// Asks: the lowest price is the best.
func TestBookSide_Asks(t *testing.T) {
	s := newTestSide(false)
	l100, l101, l99 := &PriceLevel{}, &PriceLevel{}, &PriceLevel{}

	s.put(100, l100) // first level of an empty side
	assertBest(t, s, 100, l100)

	s.put(101, l101) // worse: best unchanged
	assertBest(t, s, 100, l100)

	s.put(99, l99) // better: becomes the best
	assertBest(t, s, 99, l99)

	assert.True(t, s.delete(100)) // not the best: best unchanged
	assertBest(t, s, 99, l99)

	assert.False(t, s.delete(98)) // no such level: nothing changes
	assertBest(t, s, 99, l99)

	assert.True(t, s.delete(99)) // the best: the next best comes from the structure
	assertBest(t, s, 101, l101)

	assert.True(t, s.delete(101)) // the last level: the side is empty
	assertEmpty(t, s)
}

// Bids: the highest price is the best.
func TestBookSide_Bids(t *testing.T) {
	s := newTestSide(true)
	l100, l99, l101 := &PriceLevel{}, &PriceLevel{}, &PriceLevel{}

	s.put(100, l100)
	assertBest(t, s, 100, l100)

	s.put(99, l99) // worse: best unchanged
	assertBest(t, s, 100, l100)

	s.put(101, l101) // better: becomes the best
	assertBest(t, s, 101, l101)

	assert.True(t, s.delete(101)) // the best: the next best comes from the structure
	assertBest(t, s, 100, l100)

	assert.True(t, s.delete(99)) // not the best: best unchanged
	assertBest(t, s, 100, l100)

	assert.True(t, s.delete(100))
	assertEmpty(t, s)
}

// Putting a level at the best price replaces the cached level as well as the stored one.
func TestBookSide_PutAtBestPriceReplacesCachedLevel(t *testing.T) {
	s := newTestSide(false)
	old, replacement := &PriceLevel{}, &PriceLevel{}

	s.put(100, old)
	s.put(100, replacement)

	assertBest(t, s, 100, replacement)
}
