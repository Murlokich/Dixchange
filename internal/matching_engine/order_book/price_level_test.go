package orderbook

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertQueue walks the level from head to tail and checks that it holds exactly want, in order (by identity, not
// by value), with consistent back links, level pointers and tail.
func assertQueue(t *testing.T, level *PriceLevel, want ...*Order) {
	t.Helper()
	var prev *Order
	i := 0
	for order := level.head; order != nil; order = order.next {
		require.Less(t, i, len(want), "more orders in the level than expected")
		require.Same(t, want[i], order, "order %d", i)
		require.Same(t, prev, order.prev, "prev of order %d", i)
		require.Same(t, level, order.level, "level of order %d", i)
		prev = order
		i++
	}
	require.Len(t, want, i, "fewer orders in the level than expected")
	require.Same(t, prev, level.tail)
}

func TestPriceLevel_PushBackKeepsArrivalOrder(t *testing.T) {
	level := &PriceLevel{head: nil, tail: nil}
	assert.True(t, level.empty())

	a, b, c := &Order{}, &Order{}, &Order{}
	level.pushBack(a)
	level.pushBack(b)
	level.pushBack(c)

	assert.False(t, level.empty())
	assertQueue(t, level, a, b, c)
}

func TestPriceLevel_Remove(t *testing.T) {
	tests := []struct {
		name   string
		remove int
		want   []int
	}{
		{name: "head", remove: 0, want: []int{1, 2}},
		{name: "middle", remove: 1, want: []int{0, 2}},
		{name: "tail", remove: 2, want: []int{0, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			level := &PriceLevel{head: nil, tail: nil}
			orders := []*Order{{}, {}, {}}
			for _, order := range orders {
				level.pushBack(order)
			}

			removed := orders[tt.remove]
			level.remove(removed)

			want := make([]*Order, len(tt.want))
			for i, idx := range tt.want {
				want[i] = orders[idx]
			}
			assertQueue(t, level, want...)
			assert.Nil(t, removed.prev)
			assert.Nil(t, removed.next)
			assert.Nil(t, removed.level)
		})
	}
}

func TestPriceLevel_RemoveLastEmptiesLevel(t *testing.T) {
	level := &PriceLevel{head: nil, tail: nil}
	order := &Order{}
	level.pushBack(order)

	level.remove(order)

	assert.True(t, level.empty())
	assertQueue(t, level)
}

func TestPriceLevel_GetStats(t *testing.T) {
	level := &PriceLevel{head: nil, tail: nil}
	level.pushBack(&Order{RemainingQuantity: 3})
	level.pushBack(&Order{RemainingQuantity: 4})

	assert.Equal(t, PriceLevelStats{Price: 100, Size: 7, Count: 2}, level.GetStats(100))
}
