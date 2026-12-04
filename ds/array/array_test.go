package array_test

import (
	"testing"

	"github.com/Murlokich/Dixchange/ds/array"
	"github.com/stretchr/testify/require"
)

// The behaviour shared with the other structures is tested in package ds; these tests cover the
// segments: several ticks, gaps between segments and invalid segments.

// A price grid like Reg NMS, in 1/10,000 USD: $0.0001 steps below $1, $0.01 steps from $1 up.
func newPriceGrid() *array.Array[string] {
	return array.New[string](
		array.Segment{MinKey: 1, MaxKey: 9_999, Tick: 1},
		array.Segment{MinKey: 10_000, MaxKey: 20_000, Tick: 100},
	)
}

func TestSegments_KeysOnTheGrid(t *testing.T) {
	a := newPriceGrid()
	keys := []int64{1, 9_999, 10_000, 10_100, 20_000}
	for _, key := range keys {
		a.Put(key, "v")
	}
	require.Equal(t, len(keys), a.Len())
	for _, key := range keys {
		_, ok := a.Get(key)
		require.True(t, ok, "key %d", key)
	}
}

func TestSegments_KeysOffTheGrid(t *testing.T) {
	a := newPriceGrid()
	a.Put(10_000, "v")
	// below the first segment, off the second segment's tick, above the last segment
	for _, key := range []int64{0, 10_050, 20_100} {
		_, ok := a.Get(key)
		require.False(t, ok, "key %d", key)
		require.False(t, a.Delete(key), "key %d", key)
		require.Panics(t, func() { a.Put(key, "v") }, "key %d", key)
	}
	require.Equal(t, 1, a.Len())
}

// Min and Max move from one segment to the other when the last key of a segment is deleted.
func TestSegments_MinMaxAcrossSegments(t *testing.T) {
	a := newPriceGrid()
	for _, key := range []int64{5, 9_999, 10_000, 15_000} {
		a.Put(key, "v")
	}
	requireMinMax(t, a, 5, 15_000)

	require.True(t, a.Delete(5))
	require.True(t, a.Delete(9_999))
	requireMinMax(t, a, 10_000, 15_000)

	require.True(t, a.Delete(15_000))
	require.True(t, a.Delete(10_000))
	a.Put(9_999, "v")
	requireMinMax(t, a, 9_999, 9_999)
}

// Keys between two segments are rejected, and Min and Max skip the gap.
func TestSegments_Gap(t *testing.T) {
	a := array.New[string](
		array.Segment{MinKey: 0, MaxKey: 10, Tick: 1},
		array.Segment{MinKey: 100, MaxKey: 200, Tick: 10},
	)
	require.Panics(t, func() { a.Put(50, "v") })
	_, ok := a.Get(50)
	require.False(t, ok)

	a.Put(5, "v")
	a.Put(150, "v")
	requireMinMax(t, a, 5, 150)
	require.True(t, a.Delete(5))
	requireMinMax(t, a, 150, 150)
	a.Put(10, "v")
	require.True(t, a.Delete(150))
	requireMinMax(t, a, 10, 10)
}

func TestNew_InvalidSegments(t *testing.T) {
	tests := []struct {
		name     string
		segments []array.Segment
	}{
		{name: "no segments", segments: nil},
		{name: "zero tick", segments: []array.Segment{{MinKey: 0, MaxKey: 10, Tick: 0}}},
		{name: "min above max", segments: []array.Segment{{MinKey: 10, MaxKey: 0, Tick: 1}}},
		{name: "max not on the tick", segments: []array.Segment{{MinKey: 0, MaxKey: 15, Tick: 10}}},
		{name: "overlapping", segments: []array.Segment{
			{MinKey: 0, MaxKey: 10, Tick: 1}, {MinKey: 5, MaxKey: 20, Tick: 1},
		}},
		{name: "sharing a key", segments: []array.Segment{
			{MinKey: 0, MaxKey: 10, Tick: 1}, {MinKey: 10, MaxKey: 20, Tick: 1},
		}},
		{name: "descending", segments: []array.Segment{
			{MinKey: 20, MaxKey: 30, Tick: 1}, {MinKey: 0, MaxKey: 10, Tick: 1},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Panics(t, func() { array.New[string](tc.segments...) })
		})
	}
}

func requireMinMax(t *testing.T, a *array.Array[string], wantMin, wantMax int64) {
	t.Helper()
	key, _, ok := a.Min()
	require.True(t, ok)
	require.Equal(t, wantMin, key)
	key, _, ok = a.Max()
	require.True(t, ok)
	require.Equal(t, wantMax, key)
}
