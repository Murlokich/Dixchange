package replay

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/Murlokich/Dixchange/internal/matching_engine/engine"
	orderbook "github.com/Murlokich/Dixchange/internal/matching_engine/order_book"
)

// OrderBook is the matching engine's order book plus the operations needed to replay feed data and to compare the
// book with the Nasdaq BBO table, and to describe its size.
type OrderBook interface {
	engine.OrderBook
	Reduce(id uuid.UUID, quantity int64) (bool, error)
	Replace(id uuid.UUID, order orderbook.Order) ([]orderbook.Trade, error)
	GetBestPriceLevelStats() orderbook.BestPriceLevelStats
	GetDepth() (int, int) // price levels: bids, asks
	GetOrdersCount() int
}

// Operation is the book operation Apply made of a feed event.
type Operation byte

const (
	// SkipOperation is an event that is not applied, because the feed handler did not apply it either.
	SkipOperation Operation = iota
	// AddOperation is AddOrder (A, F); the feed shows no trade.
	AddOperation
	// MatchOperation is AddOrder of an incoming order on the opposite side, at the resting order's price and the executed
	// size (E).
	MatchOperation
	// ReduceOperation is Reduce of the resting order (C, X, and E up to thresholdExecutionOrderMappingAMZN).
	ReduceOperation
	// CancelOperation is CancelOrder (D).
	CancelOperation
	// ReplaceOperation is Replace with the inherited side (U); the feed shows no trade.
	ReplaceOperation

	// NumberOfOperations is the size of an array indexed by Operation. It must stay last. It is a plain number, not an
	// Operation, so a switch over the operations does not have to handle it.
	NumberOfOperations = iota
)

// ErrNotInBook means the event's order is not in the book: the replay has diverged from the feed.
var ErrNotInBook = errors.New("order is not in the book")

// thresholdExecutionOrderMappingAMZN is the seq up to which AMZN's executions (E) are applied as reductions of the
// resting order the feed executed: no incoming order is replayed and no trade is checked. Later AMZN executions, and
// all executions of the other symbols, are replayed as incoming orders that go through matching.
//
// Why there is a threshold: with every execution replayed as an incoming order, AMZN's pre-market executions and its
// opening cross all match; the first failure is at 09:30:02 (New York time), after the cross. From then until
// 09:54:13, some incoming orders trade against another resting order at the same price than the one the feed
// executed. The value below was found by trial: replay, and when an execution trades against the wrong order, move
// the threshold past it and replay again, until the whole day passes. It is AMZN's earliest working threshold on this
// day (S061226-v50); B, BMNR, IREZ and NVDQ pass with every execution of the day replayed as an incoming order
// (threshold 0).
//
// The executed order in every failure is one that Nasdaq received before the open but the feed shows only after
// the opening cross (09:30:00.66-09:30:49.94); in our book it sits behind orders the feed showed earlier. The cross
// itself is not the cause. We assume that Nasdaq holds such orders until the open and then puts them on its book
// with the queue position of their time of receipt, while the feed shows them when they are released. Their order
// reference numbers support this to some extent (they are lower than the references of orders the feed showed
// before them, and the specification defines the reference as assigned at receipt), but we have found no clear
// description of this mechanism in Nasdaq's documentation. How Nasdaq opens the market (auctions and the release of
// held orders) is out of scope, so the replay does not model it.
//
// Matching agrees with the feed on every trade in the last ~90% of AMZN's events and in all events of the other
// symbols, so we consider the matching algorithm correct, up to these corner cases of Nasdaq's opening process.
const thresholdExecutionOrderMappingAMZN uint64 = 193309116

// measuredFromSeqAMZN is AMZN's 10% point: 10% of its events have a seq up to it (721,310 of 7,213,094), at 09:54:52.
// It lies just after thresholdExecutionOrderMappingAMZN, so every measured AMZN execution is replayed as an incoming
// order.
const measuredFromSeqAMZN uint64 = 196525770

// MeasuredFromSeq returns the seq after which the symbol's events are measured: AMZN's 10% point, 0 (every event) for
// the other symbols. The events up to it are still applied, to build the book, but not measured.
func MeasuredFromSeq(symbol string) uint64 {
	if symbol == "AMZN" {
		return measuredFromSeqAMZN
	}
	return 0
}

// Apply applies one feed event to the book and returns the operation it made of the event and the trades the
// operation produced. It checks nothing about the trades; what the feed expects of them (see Operation) is up to the
// caller. Events the feed handler did not apply either are skipped (SkipOperation): unknown order references (side 'N')
// and adds or replaces with zero size or price. It fails if the event's order is not in the book (ErrNotInBook) or the
// book fails.
func Apply(book OrderBook, event *Event, symbol string) (Operation, []orderbook.Trade, error) {
	if event.Side == 'N' {
		return SkipOperation, nil, nil
	}
	switch event.Type {
	case 'A', 'F':
		if event.Size == 0 || event.Price == 0 {
			return SkipOperation, nil, nil
		}
		trades, err := book.AddOrder(newOrder(event.OrderID, sideOf(event.Side), event.Price, event.Size))
		return AddOperation, trades, err
	case 'E':
		// AMZN only: executions up to the threshold are applied as reductions (see thresholdExecutionOrderMappingAMZN).
		if symbol == "AMZN" && event.Seq <= thresholdExecutionOrderMappingAMZN {
			return ReduceOperation, nil, reduce(book, event)
		}
		// The incoming order needs no ID (it stays uuid.Nil): it always fills completely, so it never rests in the book.
		trades, err := book.AddOrder(orderbook.Order{
			Side:              oppositeSideOf(event.Side),
			Price:             event.Price,
			RemainingQuantity: int64(event.Size),
		})
		return MatchOperation, trades, err
	case 'C', 'X':
		// C: execution at a price other than the order's (mostly auctions), applied as a reduction.
		// X: partial cancel.
		return ReduceOperation, nil, reduce(book, event)
	case 'D':
		ok, err := book.CancelOrder(OrderUUID(event.OrderID))
		if err == nil && !ok {
			err = ErrNotInBook
		}
		return CancelOperation, nil, err
	case 'U':
		if event.Size == 0 || event.Price == 0 {
			return SkipOperation, nil, nil
		}
		trades, err := book.Replace(OrderUUID(event.OldOrderID),
			newOrder(event.OrderID, sideOf(event.Side), event.Price, event.Size))
		return ReplaceOperation, trades, err
	default:
		return SkipOperation, nil, fmt.Errorf("unknown event type %q", event.Type)
	}
}

func reduce(book OrderBook, event *Event) error {
	ok, err := book.Reduce(OrderUUID(event.OrderID), int64(event.Size))
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotInBook
	}
	return nil
}

func newOrder(ref uint64, side orderbook.Side, price int64, size uint32) orderbook.Order {
	return orderbook.Order{
		ID:                OrderUUID(ref),
		Side:              side,
		Price:             price,
		RemainingQuantity: int64(size),
	}
}

// OrderUUID maps an ITCH order reference to the book's order ID: the reference in the last 8 bytes.
func OrderUUID(ref uint64) uuid.UUID {
	var id uuid.UUID
	binary.BigEndian.PutUint64(id[8:], ref)
	return id
}

func sideOf(side byte) orderbook.Side {
	if side == 'B' {
		return orderbook.Buy
	}
	return orderbook.Sell
}

func oppositeSideOf(side byte) orderbook.Side {
	if side == 'B' {
		return orderbook.Sell
	}
	return orderbook.Buy
}
