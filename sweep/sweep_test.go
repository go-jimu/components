package sweep_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/go-jimu/components/sweep"
)

func listing[T any](items ...T) func(context.Context) ([]T, error) {
	return func(context.Context) ([]T, error) { return items, nil }
}

func TestEachRunsEveryItemInOrder(t *testing.T) {
	var got []int
	err := sweep.Each(t.Context(), listing(1, 2, 3), func(_ context.Context, n int) error {
		got = append(got, n)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []int{1, 2, 3}, got)
}

func TestEachKeepsAFailureFromTheOtherItems(t *testing.T) {
	errSecond, errThird := errors.New("second"), errors.New("third")
	var ran []int
	err := sweep.Each(t.Context(), listing(1, 2, 3, 4), func(_ context.Context, n int) error {
		ran = append(ran, n)
		switch n {
		case 2:
			return errSecond
		case 3:
			return errThird
		}
		return nil
	})
	assert.Equal(t, []int{1, 2, 3, 4}, ran)
	var failures *sweep.Failures
	require.ErrorAs(t, err, &failures)
	assert.Equal(t, 4, failures.Listed)
	assert.Equal(t, []error{errSecond, errThird}, failures.Errs)
	require.ErrorIs(t, err, errSecond)
	require.ErrorIs(t, err, errThird)
	assert.Contains(t, err.Error(), "2 of 4 items failed")
}

func TestEachReturnsTheListingErrorWithoutWork(t *testing.T) {
	errList := errors.New("list")
	err := sweep.Each(t.Context(), func(context.Context) ([]int, error) { return []int{1}, errList }, func(context.Context, int) error {
		t.Fatal("work ran after due failed")
		return nil
	})
	require.ErrorIs(t, err, errList)
	var failures *sweep.Failures
	assert.NotErrorAs(t, err, &failures)
}

func TestEachWithNothingDue(t *testing.T) {
	require.NoError(t, sweep.Each(t.Context(), listing[int](), func(context.Context, int) error { return errors.New("ran") }))
}

func TestEachRejectsNilFunctions(t *testing.T) {
	require.ErrorIs(t, sweep.Each[int](t.Context(), nil, func(context.Context, int) error { return nil }), sweep.ErrNilFunc)
	require.ErrorIs(t, sweep.Each(t.Context(), listing(1), nil), sweep.ErrNilFunc)
}

func TestEachBoundsConcurrency(t *testing.T) {
	const limit = 3
	var active, most atomic.Int64
	release := make(chan struct{})
	started := make(chan struct{}, 8)
	done := make(chan error, 1)
	go func() {
		done <- sweep.Each(context.Background(), listing(1, 2, 3, 4, 5, 6, 7, 8), func(context.Context, int) error {
			now := active.Add(1)
			for {
				seen := most.Load()
				if now <= seen || most.CompareAndSwap(seen, now) {
					break
				}
			}
			started <- struct{}{}
			<-release
			active.Add(-1)
			return nil
		}, sweep.WithConcurrency(limit), sweep.WithConcurrency(0), nil)
	}()
	for range limit {
		<-started
	}
	assert.Equal(t, int64(limit), active.Load())
	close(release)
	require.NoError(t, <-done)
	assert.Equal(t, int64(limit), most.Load())
}

func TestEachStopsStartingItemsWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	errFirst := errors.New("first")
	var ran []int
	err := sweep.Each(ctx, listing(1, 2, 3), func(_ context.Context, n int) error {
		ran = append(ran, n)
		cancel()
		return errFirst
	})
	assert.Equal(t, []int{1}, ran)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, errFirst)
	var failures *sweep.Failures
	require.ErrorAs(t, err, &failures)
	assert.Equal(t, 3, failures.Listed)
}

func TestEachWithAnEndedContextListsNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := sweep.Each(ctx, func(context.Context) ([]int, error) {
		t.Fatal("due ran on an ended context")
		return nil, nil
	}, func(context.Context, int) error { return nil })
	require.ErrorIs(t, err, context.Canceled)
}

func TestEachRaisesAPanicAfterTheStartedItemsReturn(t *testing.T) {
	var mu sync.Mutex
	finished := 0
	assert.PanicsWithValue(t, "boom", func() {
		_ = sweep.Each(context.Background(), listing(1, 2, 3, 4), func(_ context.Context, n int) error {
			if n == 1 {
				panic("boom")
			}
			mu.Lock()
			finished++
			mu.Unlock()
			return nil
		}, sweep.WithConcurrency(2))
	})
	assert.Equal(t, 3, finished)
}
