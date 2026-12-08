package idempotencytest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/go-jimu/components/idempotency"
	"github.com/go-jimu/components/transaction"
)

// Harness is one empty idempotency.Store under test, the Transactor of its
// database, and the Transactor of another database whose transactions are
// foreign to it.
type Harness struct {
	Store      idempotency.Store
	Transactor transaction.Transactor
	Foreign    transaction.Transactor
}

// TestStore checks a Store adapter against the idempotency.Store contract; see
// "Writing a store" in package idempotency.
func TestStore(t *testing.T, newHarness func(t *testing.T) Harness) {
	t.Helper()
	for _, c := range storeCases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			c.run(t, h, time.Now().Truncate(time.Millisecond))
		})
	}
}

var storeCases = []struct {
	name string
	run  func(t *testing.T, h Harness, base time.Time)
}{
	{"AcquireInProgressCompleteReplay", func(t *testing.T, h Harness, base time.Time) {
		req := idempotency.AcquireRequest{
			Scope:       "order.create",
			Key:         "key-1",
			Fingerprint: "fp-1",
			Owner:       "pod-a",
			Now:         base,
			LeaseUntil:  base.Add(30 * time.Second),
			ExpiresAt:   base.Add(24 * time.Hour),
		}
		res, err := h.Store.Acquire(context.Background(), req)
		if err != nil || res.Outcome != idempotency.AcquireNew || res.Lease.Attempt != 1 {
			t.Fatalf("first Acquire = (%+v, %v), want AcquireNew attempt 1", res, err)
		}

		// Concurrent duplicate sees AcquireInProgress.
		dup, err := h.Store.Acquire(context.Background(), req)
		if err != nil || dup.Outcome != idempotency.AcquireInProgress {
			t.Fatalf("concurrent Acquire = (%+v, %v), want AcquireInProgress", dup, err)
		}

		// Complete stores response snapshot.
		payload := []byte(`{"id":"ord-1"}`)
		if err := h.Store.Complete(context.Background(), res.Lease, payload, base.Add(24*time.Hour)); err != nil {
			t.Fatalf("Complete = %v", err)
		}

		// Later retry sees AcquireCompleted with exact response.
		replay, err := h.Store.Acquire(context.Background(), req)
		if err != nil || replay.Outcome != idempotency.AcquireCompleted || !bytes.Equal(replay.Record.Response, payload) {
			t.Fatalf("replay Acquire = (%+v, %v), want AcquireCompleted with %s", replay, err, payload)
		}
	}},
	{"FingerprintMismatchRejectedInBothStates", func(t *testing.T, h Harness, base time.Time) {
		req := idempotency.AcquireRequest{
			Scope:       "order.create",
			Key:         "key-1",
			Fingerprint: "fp-a",
			Owner:       "pod-a",
			Now:         base,
			LeaseUntil:  base.Add(30 * time.Second),
			ExpiresAt:   base.Add(24 * time.Hour),
		}
		res, err := h.Store.Acquire(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}

		other := req
		other.Fingerprint = "fp-b"
		if _, err := h.Store.Acquire(context.Background(), other); !errors.Is(err, idempotency.ErrFingerprintMismatch) {
			t.Fatalf("in-progress mismatch = %v, want ErrFingerprintMismatch", err)
		}

		if err := h.Store.Complete(context.Background(), res.Lease, []byte("ok"), base.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if _, err := h.Store.Acquire(context.Background(), other); !errors.Is(err, idempotency.ErrFingerprintMismatch) {
			t.Fatalf("completed mismatch = %v, want ErrFingerprintMismatch", err)
		}
	}},
	{"LeaseExpiryTakeoverAndFencing", func(t *testing.T, h Harness, base time.Time) {
		req1 := idempotency.AcquireRequest{
			Scope:       "pay",
			Key:         "key-1",
			Fingerprint: "fp-1",
			Owner:       "pod-a",
			Now:         base,
			LeaseUntil:  base.Add(10 * time.Second),
			ExpiresAt:   base.Add(time.Hour),
		}
		res1, err := h.Store.Acquire(context.Background(), req1)
		if err != nil {
			t.Fatal(err)
		}

		req2 := req1
		req2.Owner = "pod-b"
		req2.Now = base.Add(15 * time.Second)
		req2.LeaseUntil = req2.Now.Add(10 * time.Second)
		res2, err := h.Store.Acquire(context.Background(), req2)
		if err != nil || res2.Outcome != idempotency.AcquireNew || res2.Lease.Attempt != 2 {
			t.Fatalf("takeover Acquire = (%+v, %v), want AcquireNew attempt 2", res2, err)
		}

		// Stale owner fenced out on both Complete and Release.
		if err := h.Store.Complete(context.Background(), res1.Lease, []byte("stale"), base.Add(time.Hour)); !errors.Is(err, idempotency.ErrLeaseLost) {
			t.Fatalf("stale Complete = %v, want ErrLeaseLost", err)
		}
		if err := h.Store.Release(context.Background(), res1.Lease); !errors.Is(err, idempotency.ErrLeaseLost) {
			t.Fatalf("stale Release = %v, want ErrLeaseLost", err)
		}

		// Active owner completes cleanly.
		if err := h.Store.Complete(context.Background(), res2.Lease, []byte("fresh"), base.Add(time.Hour)); err != nil {
			t.Fatalf("active Complete = %v", err)
		}
	}},
	{"CompleteJoinsTransactionAndRejectsForeign", func(t *testing.T, h Harness, base time.Time) {
		req := idempotency.AcquireRequest{
			Scope:       "user.create",
			Key:         "key-tx",
			Fingerprint: "fp-tx",
			Owner:       "pod-a",
			Now:         base,
			LeaseUntil:  base.Add(time.Minute),
			ExpiresAt:   base.Add(time.Hour),
		}
		res, err := h.Store.Acquire(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}

		// Foreign transaction rejected.
		err = h.Foreign.Within(context.Background(), func(ctx context.Context) error {
			return h.Store.Complete(ctx, res.Lease, []byte("x"), base.Add(time.Hour))
		})
		if !errors.Is(err, transaction.ErrForeignTransaction) {
			t.Fatalf("foreign tx Complete = %v, want ErrForeignTransaction", err)
		}

		// Rolled-back transaction leaves record in_progress.
		rollback := errors.New("abort")
		err = h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			if err := h.Store.Complete(ctx, res.Lease, []byte("rolled-back"), base.Add(time.Hour)); err != nil {
				return err
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatalf("Within rollback = %v", err)
		}
		check, err := h.Store.Acquire(context.Background(), req)
		if err != nil || check.Outcome != idempotency.AcquireInProgress {
			t.Fatalf("after rollback Acquire = (%+v, %v), want AcquireInProgress", check, err)
		}

		// Committed transaction makes StatusCompleted durable.
		err = h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			return h.Store.Complete(ctx, res.Lease, []byte("committed"), base.Add(time.Hour))
		})
		if err != nil {
			t.Fatalf("Within commit = %v", err)
		}
		replay, err := h.Store.Acquire(context.Background(), req)
		if err != nil || replay.Outcome != idempotency.AcquireCompleted || string(replay.Record.Response) != "committed" {
			t.Fatalf("after commit Acquire = (%+v, %v), want committed", replay, err)
		}
	}},
	{"ReleaseFreesInProgressAndRejectsCompleted", func(t *testing.T, h Harness, base time.Time) {
		req := idempotency.AcquireRequest{
			Scope:       "op",
			Key:         "key-rel",
			Fingerprint: "fp-1",
			Owner:       "pod-a",
			Now:         base,
			LeaseUntil:  base.Add(time.Minute),
			ExpiresAt:   base.Add(time.Hour),
		}
		res1, err := h.Store.Acquire(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Store.Release(context.Background(), res1.Lease); err != nil {
			t.Fatalf("Release = %v", err)
		}

		// After release, re-acquire starts fresh at Attempt 1 (even with different fingerprint).
		req.Fingerprint = "fp-new"
		res2, err := h.Store.Acquire(context.Background(), req)
		if err != nil || res2.Outcome != idempotency.AcquireNew || res2.Lease.Attempt != 1 {
			t.Fatalf("re-acquire after release = (%+v, %v)", res2, err)
		}
		if err := h.Store.Complete(context.Background(), res2.Lease, []byte("done"), base.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := h.Store.Release(context.Background(), res2.Lease); !errors.Is(err, idempotency.ErrLeaseLost) {
			t.Fatalf("Release completed = %v, want ErrLeaseLost", err)
		}
	}},
	{"AcquireAndReleaseCommitOutsideCallerTransaction", func(t *testing.T, h Harness, base time.Time) {
		req := idempotency.AcquireRequest{
			Scope:       "op",
			Key:         "key-detached",
			Fingerprint: "fp-1",
			Owner:       "pod-a",
			Now:         base,
			LeaseUntil:  base.Add(time.Minute),
			ExpiresAt:   base.Add(time.Hour),
		}
		rollback := errors.New("caller rolls back")
		var lease idempotency.Lease
		err := h.Transactor.Within(context.Background(), func(txCtx context.Context) error {
			res, err := h.Store.Acquire(txCtx, req)
			if err != nil || res.Outcome != idempotency.AcquireNew {
				t.Fatalf("Acquire in a transaction = (%+v, %v), want AcquireNew", res, err)
			}
			lease = res.Lease
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatalf("Within = %v, want the caller's rollback", err)
		}
		// The caller's rollback leaves the lease in place.
		if dup, err := h.Store.Acquire(context.Background(), req); err != nil || dup.Outcome != idempotency.AcquireInProgress {
			t.Fatalf("Acquire after the caller's rollback = (%+v, %v), want AcquireInProgress", dup, err)
		}

		err = h.Transactor.Within(context.Background(), func(txCtx context.Context) error {
			if err := h.Store.Release(txCtx, lease); err != nil {
				t.Fatalf("Release in a transaction = %v", err)
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatalf("Within = %v, want the caller's rollback", err)
		}
		// The caller's rollback leaves the release in place.
		res, err := h.Store.Acquire(context.Background(), req)
		if err != nil || res.Outcome != idempotency.AcquireNew {
			t.Fatalf("Acquire after a rolled-back caller's Release = (%+v, %v), want AcquireNew", res, err)
		}

		if err := h.Store.Complete(context.Background(), res.Lease, []byte("done"), base.Add(time.Hour)); err != nil {
			t.Fatalf("Complete = %v", err)
		}
		err = h.Transactor.Within(context.Background(), func(txCtx context.Context) error {
			if n, err := h.Store.Purge(txCtx, base.Add(2*time.Hour)); err != nil || n != 1 {
				t.Fatalf("Purge in a transaction = (%d, %v), want 1", n, err)
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatalf("Within = %v, want the caller's rollback", err)
		}
		// The caller's rollback leaves the purge in place.
		if n, err := h.Store.Purge(context.Background(), base.Add(2*time.Hour)); err != nil || n != 0 {
			t.Fatalf("Purge after a rolled-back caller's Purge = (%d, %v), want 0", n, err)
		}
	}},
	{"PurgeDeletesExpiredOnly", func(t *testing.T, h Harness, base time.Time) {
		expiredReq := idempotency.AcquireRequest{
			Scope: "s", Key: "old", Fingerprint: "f", Owner: "o",
			Now: base.Add(-2 * time.Hour), LeaseUntil: base.Add(-time.Hour), ExpiresAt: base.Add(-time.Hour),
		}
		freshReq := idempotency.AcquireRequest{
			Scope: "s", Key: "fresh", Fingerprint: "f", Owner: "o",
			Now: base, LeaseUntil: base.Add(time.Minute), ExpiresAt: base.Add(time.Hour),
		}
		r1, err := h.Store.Acquire(context.Background(), expiredReq)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Store.Complete(context.Background(), r1.Lease, []byte("1"), base.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		r2, err := h.Store.Acquire(context.Background(), freshReq)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Store.Complete(context.Background(), r2.Lease, []byte("2"), base.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}

		n, err := h.Store.Purge(context.Background(), base)
		if err != nil || n != 1 {
			t.Fatalf("Purge = (%d, %v), want (1, nil)", n, err)
		}
		// Fresh record still replays; expired record acquires anew.
		if res, err := h.Store.Acquire(context.Background(), freshReq); err != nil || res.Outcome != idempotency.AcquireCompleted {
			t.Fatalf("fresh after Purge = (%+v, %v)", res, err)
		}
		reacquire := expiredReq
		reacquire.Now = base
		reacquire.LeaseUntil = base.Add(time.Minute)
		reacquire.ExpiresAt = base.Add(time.Hour)
		if res, err := h.Store.Acquire(context.Background(), reacquire); err != nil || res.Outcome != idempotency.AcquireNew {
			t.Fatalf("expired after Purge = (%+v, %v)", res, err)
		}
	}},
	{"PurgePreservesActiveLease", func(t *testing.T, h Harness, base time.Time) {
		req := idempotency.AcquireRequest{
			Scope:       "s",
			Key:         "active-lease",
			Fingerprint: "fp-1",
			Owner:       "pod-a",
			Now:         base,
			LeaseUntil:  base.Add(time.Minute),
			ExpiresAt:   base.Add(-time.Second), // ExpiresAt in past, LeaseUntil still active
		}
		if _, err := h.Store.Acquire(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		n, err := h.Store.Purge(context.Background(), base)
		if err != nil || n != 0 {
			t.Fatalf("Purge active lease = (%d, %v), want (0, nil)", n, err)
		}
		check, err := h.Store.Acquire(context.Background(), req)
		if err != nil || check.Outcome != idempotency.AcquireInProgress {
			t.Fatalf("Acquire after Purge = (%+v, %v), want AcquireInProgress", check, err)
		}
	}},
	{"ExpiredLeaseTakeoverRejectsMismatchedFingerprint", func(t *testing.T, h Harness, base time.Time) {
		req := idempotency.AcquireRequest{
			Scope:       "pay",
			Key:         "key-fp",
			Fingerprint: "fp-a",
			Owner:       "pod-a",
			Now:         base,
			LeaseUntil:  base.Add(10 * time.Second),
			ExpiresAt:   base.Add(time.Hour),
		}
		if _, err := h.Store.Acquire(context.Background(), req); err != nil {
			t.Fatal(err)
		}

		takeover := req
		takeover.Owner = "pod-b"
		takeover.Fingerprint = "fp-b"
		takeover.Now = base.Add(15 * time.Second)
		takeover.LeaseUntil = takeover.Now.Add(10 * time.Second)
		if _, err := h.Store.Acquire(context.Background(), takeover); !errors.Is(err, idempotency.ErrFingerprintMismatch) {
			t.Fatalf("expired lease takeover with wrong fp = %v, want ErrFingerprintMismatch", err)
		}
	}},
	{"ExpiredRecordReacquireAllowsNewFingerprint", func(t *testing.T, h Harness, base time.Time) {
		req := idempotency.AcquireRequest{
			Scope:       "pay",
			Key:         "key-exp",
			Fingerprint: "fp-a",
			Owner:       "pod-a",
			Now:         base,
			LeaseUntil:  base.Add(10 * time.Second),
			ExpiresAt:   base.Add(time.Hour),
		}
		r1, err := h.Store.Acquire(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Store.Complete(context.Background(), r1.Lease, []byte("old"), base.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}

		// After ExpiresAt (even without Purge), key can be acquired anew with a new fingerprint.
		reacquire := req
		reacquire.Fingerprint = "fp-b"
		reacquire.Now = base.Add(2 * time.Hour)
		reacquire.LeaseUntil = reacquire.Now.Add(10 * time.Second)
		reacquire.ExpiresAt = reacquire.Now.Add(time.Hour)
		r2, err := h.Store.Acquire(context.Background(), reacquire)
		if err != nil || r2.Outcome != idempotency.AcquireNew || r2.Lease.Attempt != 1 {
			t.Fatalf("reacquire expired record = (%+v, %v), want AcquireNew attempt 1", r2, err)
		}
	}},
	{"InTxCompleteHoldsLockAgainstConcurrentExpiredLeaseAcquire", func(t *testing.T, h Harness, base time.Time) {
		req := idempotency.AcquireRequest{
			Scope:       "order.create",
			Key:         "key-lock",
			Fingerprint: "fp-1",
			Owner:       "pod-a",
			Now:         base,
			LeaseUntil:  base.Add(10 * time.Second),
			ExpiresAt:   base.Add(time.Hour),
		}
		r1, err := h.Store.Acquire(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}

		completedInTx := make(chan struct{})
		txDone := make(chan error, 1)
		type acqRes struct {
			res idempotency.AcquireResult
			err error
		}
		peerDone := make(chan acqRes, 1)

		go func() {
			txDone <- h.Transactor.Within(context.Background(), func(txCtx context.Context) error {
				if err := h.Store.Complete(txCtx, r1.Lease, []byte("done"), base.Add(time.Hour)); err != nil {
					close(completedInTx)
					return err
				}
				close(completedInTx)
				time.Sleep(20 * time.Millisecond)
				return nil
			})
		}()

		go func() {
			<-completedInTx
			peerReq := req
			peerReq.Owner = "pod-b"
			peerReq.Now = base.Add(15 * time.Second) // past LeaseUntil!
			peerReq.LeaseUntil = peerReq.Now.Add(10 * time.Second)
			res, err := h.Store.Acquire(context.Background(), peerReq)
			peerDone <- acqRes{res: res, err: err}
		}()

		if err := <-txDone; err != nil {
			t.Fatalf("committing tx = %v, want nil", err)
		}
		peer := <-peerDone
		if peer.err != nil {
			t.Fatalf("peer Acquire = %v, want nil", peer.err)
		}
		switch peer.res.Outcome {
		case idempotency.AcquireInProgress:
			// Expected for non-blocking lock simulation (in-memory store).
		case idempotency.AcquireCompleted:
			// Expected for blocking SQL row lock (waits until commit, sees completed).
			if !bytes.Equal(peer.res.Record.Response, []byte("done")) {
				t.Fatalf("peer replay response = %q, want done", peer.res.Record.Response)
			}
		default:
			t.Fatalf("peer Acquire stole committing lease: %+v", peer.res)
		}

		// Final record must be completed with "done".
		final, err := h.Store.Acquire(context.Background(), req)
		if err != nil || final.Outcome != idempotency.AcquireCompleted || !bytes.Equal(final.Record.Response, []byte("done")) {
			t.Fatalf("final Acquire = (%+v, %v), want AcquireCompleted done", final, err)
		}
	}},
	{"ScopeIsolation", func(t *testing.T, h Harness, base time.Time) {
		reqA := idempotency.AcquireRequest{
			Scope: "order.create", Key: "shared-key", Fingerprint: "fp-a", Owner: "pod-a",
			Now: base, LeaseUntil: base.Add(time.Minute), ExpiresAt: base.Add(time.Hour),
		}
		reqB := reqA
		reqB.Scope = "payment.charge"
		reqB.Fingerprint = "fp-b"

		rA, err := h.Store.Acquire(context.Background(), reqA)
		if err != nil || rA.Outcome != idempotency.AcquireNew {
			t.Fatalf("Acquire scope A = (%+v, %v)", rA, err)
		}
		rB, err := h.Store.Acquire(context.Background(), reqB)
		if err != nil || rB.Outcome != idempotency.AcquireNew {
			t.Fatalf("Acquire scope B = (%+v, %v), want independent AcquireNew", rB, err)
		}
		if err := h.Store.Complete(context.Background(), rA.Lease, []byte("resp-a"), base.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := h.Store.Complete(context.Background(), rB.Lease, []byte("resp-b"), base.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		replayA, err := h.Store.Acquire(context.Background(), reqA)
		if err != nil || replayA.Outcome != idempotency.AcquireCompleted || string(replayA.Record.Response) != "resp-a" {
			t.Fatalf("replay A = (%+v, %v)", replayA, err)
		}
		replayB, err := h.Store.Acquire(context.Background(), reqB)
		if err != nil || replayB.Outcome != idempotency.AcquireCompleted || string(replayB.Record.Response) != "resp-b" {
			t.Fatalf("replay B = (%+v, %v)", replayB, err)
		}
	}},
	{"KeysCompareExactly", func(t *testing.T, h Harness, base time.Time) {
		acquire := func(scope, key string) idempotency.AcquireResult {
			t.Helper()
			res, err := h.Store.Acquire(context.Background(), idempotency.AcquireRequest{
				Scope: scope, Key: key, Fingerprint: "fp-1", Owner: "Pod-a",
				Now: base, LeaseUntil: base.Add(30 * time.Second), ExpiresAt: base.Add(24 * time.Hour),
			})
			if err != nil {
				t.Fatalf("Acquire(%q, %q) = %v", scope, key, err)
			}
			return res
		}
		keys := keyVariants()
		var leases []idempotency.Lease
		for _, key := range keys {
			if res := acquire("order.create", key); res.Outcome != idempotency.AcquireNew {
				t.Fatalf("Acquire(order.create, %q) = %v, want AcquireNew: keys compare byte for byte", key, res.Outcome)
			} else {
				leases = append(leases, res.Lease)
			}
			if res := acquire(key, "key-1"); res.Outcome != idempotency.AcquireNew {
				t.Fatalf("Acquire(%q, key-1) = %v, want AcquireNew: scopes compare byte for byte", key, res.Outcome)
			}
		}
		for _, key := range keys {
			if res := acquire("order.create", key); res.Outcome != idempotency.AcquireInProgress {
				t.Fatalf("Acquire(order.create, %q) again = %v, want AcquireInProgress", key, res.Outcome)
			}
		}

		// Fencing compares the owner byte for byte too.
		lease := leases[0]
		for _, owner := range []string{"pod-a", "POD-A", "Pod-a "} {
			stale := lease
			stale.Owner = owner
			if err := h.Store.Complete(context.Background(), stale, []byte("x"), base.Add(24*time.Hour)); !errors.Is(err, idempotency.ErrLeaseLost) {
				t.Fatalf("Complete under owner %q of a lease held by %q = %v, want ErrLeaseLost", owner, lease.Owner, err)
			}
		}
		if err := h.Store.Complete(context.Background(), lease, []byte("x"), base.Add(24*time.Hour)); err != nil {
			t.Fatalf("Complete under the held lease = %v", err)
		}
	}},
	{"RepeatCompleteRejectedWithErrLeaseLost", func(t *testing.T, h Harness, base time.Time) {
		req := idempotency.AcquireRequest{
			Scope: "order.create", Key: "repeat-complete", Fingerprint: "fp-1", Owner: "pod-a",
			Now: base, LeaseUntil: base.Add(time.Minute), ExpiresAt: base.Add(time.Hour),
		}
		r1, err := h.Store.Acquire(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Store.Complete(context.Background(), r1.Lease, []byte("first"), base.Add(time.Hour)); err != nil {
			t.Fatalf("first Complete = %v", err)
		}
		if err := h.Store.Complete(context.Background(), r1.Lease, []byte("second"), base.Add(time.Hour)); !errors.Is(err, idempotency.ErrLeaseLost) {
			t.Fatalf("repeat Complete = %v, want ErrLeaseLost", err)
		}
		replay, err := h.Store.Acquire(context.Background(), req)
		if err != nil || string(replay.Record.Response) != "first" {
			t.Fatalf("replay = (%+v, %v), want first", replay, err)
		}
	}},
	{"ConcurrentAcquireIsExclusive", func(t *testing.T, h Harness, base time.Time) {
		const workers = 12
		runRace := func(key string, now time.Time) {
			t.Helper()
			start := make(chan struct{})
			type outcome struct {
				res idempotency.AcquireResult
				err error
			}
			results := make(chan outcome, workers)
			var wg sync.WaitGroup
			for i := range workers {
				wg.Add(1)
				go func(id int) {
					defer wg.Done()
					<-start
					res, err := h.Store.Acquire(context.Background(), idempotency.AcquireRequest{
						Scope:       "race.scope",
						Key:         key,
						Fingerprint: "fp-race",
						Owner:       fmt.Sprintf("pod-%d", id),
						Now:         now,
						LeaseUntil:  now.Add(time.Minute),
						ExpiresAt:   now.Add(time.Hour),
					})
					results <- outcome{res: res, err: err}
				}(i)
			}
			close(start)
			wg.Wait()
			close(results)

			var acquired, inProgress int
			for out := range results {
				if out.err != nil {
					t.Fatalf("concurrent Acquire(%s) unexpected error: %v", key, out.err)
				}
				switch out.res.Outcome {
				case idempotency.AcquireNew:
					acquired++
				case idempotency.AcquireInProgress:
					inProgress++
				default:
					t.Fatalf("unexpected outcome %v", out.res.Outcome)
				}
			}
			if acquired != 1 || inProgress != workers-1 {
				t.Fatalf("Acquire(%s): acquired=%d inProgress=%d, want 1 and %d", key, acquired, inProgress, workers-1)
			}
		}

		// 1. Fresh key race.
		runRace("fresh-key", base)

		// 2. Expired lease takeover race.
		if _, err := h.Store.Acquire(context.Background(), idempotency.AcquireRequest{
			Scope: "race.scope", Key: "expired-key", Fingerprint: "fp-race", Owner: "pod-orig",
			Now: base, LeaseUntil: base.Add(10 * time.Second), ExpiresAt: base.Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		runRace("expired-key", base.Add(20*time.Second))
	}},
}

// keyVariants returns keys that are pairwise different strings that a
// database collation may still compare as equal: they differ only in letter
// case, a trailing space, an accent, or Unicode normalization. A Store that
// compares keys byte for byte keeps every one apart. Each is at most six
// characters long, so it fits every key column. The inbox, idempotency, and
// outbox suites keep the same list.
func keyVariants() []string {
	return []string{
		"Key-\u00e9",  // é precomposed
		"key-\u00e9",  // letter case, which case-insensitive collations fold
		"KEY-\u00c9",  // letter case of the accented letter too
		"Key-\u00e9 ", // trailing space, which PAD SPACE collations ignore
		"Key-e\u0301", // é decomposed, which normalizing comparisons equate
		"Key-e",       // no accent, which accent-insensitive collations equate
	}
}
