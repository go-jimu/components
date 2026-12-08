// Package idempotency provides a write-side idempotency state machine for
// protecting commands and RPC endpoints against client retries, concurrent
// duplicate requests, and transaction.ErrOutcomeUnknown.
//
// Read by task:
//   - Protecting a write use case or an external call: "Usage", "Leases",
//     "Transactions".
//   - Computing request parameter fingerprints: "Fingerprints".
//   - Running periodic cleanup: "Retention".
//   - Writing a Store adapter: "Writing a store".
//
// # Usage
//
// Guard orchestrates an idempotency Store. Build it with the Transactor of the
// Store's database, and wrap a transactional write use case with DoWithin (or
// ExecuteWithin for raw bytes):
//
//	guard, err := idempotency.New(store, idempotency.WithTransactor(transactor))
//
//	fp, _ := idempotency.Fingerprint(cmd)
//	req := idempotency.Request{Scope: "user.create", Key: key, Fingerprint: fp}
//	res, replayed, err := idempotency.DoWithin(ctx, guard, req,
//		func(txCtx context.Context) (CreateUserResult, error) {
//			// Aggregate writes and event/outbox dispatches join txCtx.
//			return createUser(txCtx, cmd)
//		},
//	)
//
// For non-transactional writes, such as calling an external payment API, use
// Do or Execute, and wrap an ambiguous failure,
// such as a gateway timeout, with ErrOutcomeUnknown (see "Leases"). Pass
// req.Key to an external API that accepts an idempotency key too: once a held
// lease expires, a retry runs fn again.
//
// Do and DoWithin encode Res as JSON for the replay snapshot; for protobuf or
// custom binary payloads, use ExecuteWithin or Execute directly and compute
// deterministic fingerprints with FingerprintBytes (for example with
// proto.MarshalOptions{Deterministic: true}).
//
// # Transactions
//
// The lease and the snapshot of Execute and Do must outlive any rollback, so
// they commit on their own:
//
//   - Execute and Do run on transaction.Detach(ctx). Called inside a caller's
//     transaction, Acquire, fn, and Complete commit outside it, and a later
//     rollback of the caller keeps the snapshot, so a retry replays it
//     instead of calling the external API again. The trace, logger,
//     deadline, and cancellation of ctx stay.
//   - ExecuteWithin and DoWithin own the write transaction. They return
//     transaction.ErrNested, before taking the lease, for a ctx that is
//     already in a transaction; call them at the use case boundary.
//
// The Guard calls Store.Acquire, Store.Release, and Store.Purge on a ctx in no
// transaction, and Store.Complete on the ctx of the write transaction in
// ExecuteWithin and DoWithin.
//
// # State machine
//
// Each (Scope, Key) record moves through two persisted states:
//
//  1. StatusInProgress: acquired with an Owner, Attempt, Fingerprint, and
//     LeaseUntil. Concurrent callers with the same key and fingerprint receive
//     ErrInProgress. If the owner crashes and the lease expires, a later retry
//     reclaims the record with Attempt+1; fencing rejects any late Complete or
//     Release from the stale owner with ErrLeaseLost.
//  2. StatusCompleted: finalized with the serialized response snapshot and an
//     ExpiresAt deadline. Later retries with the same fingerprint replay the
//     stored response without re-running fn.
//
// # Leases
//
// fn runs under the lease of the in-progress record, and its ctx ends no
// later than the lease, so fn stops before another caller can reclaim the
// record. ExecuteWithin and DoWithin take the lease outside the write
// transaction and call Store.Complete inside the same Within of the Guard's
// Transactor as the business writes, so business state and completion commit
// atomically.
//
// How a call fails decides the lease:
//
//   - Released, so the caller can retry at once: nothing took effect. In
//     ExecuteWithin and DoWithin, fn fails, panics, or its ctx ends before
//     commit begins, or DoWithin's response fails to encode, and the
//     transaction rolls back; or Commit fails with an error the Driver reports
//     as rolled back (see "Conflict and unknown outcome" in package
//     transaction). In Execute and Do, fn returns any other error while its
//     ctx is live.
//   - Held until it expires: the write may have taken effect, and the error
//     matches ErrOutcomeUnknown. fn's error matches ErrOutcomeUnknown, the
//     commit outcome is unknown, Execute's fn returns after its ctx ended,
//     Do's response fails to encode after fn succeeded, or Execute's
//     Store.Complete fails (except ErrLeaseLost, when the lease is already
//     gone). A panic in Execute's fn holds the lease too.
//
// After an unknown commit outcome, a retry replays the response if the commit
// succeeded, and reclaims the record once the lease expires if it rolled
// back.
//
// # Fingerprints
//
// Fingerprint computes a canonical SHA-256 hex digest of a request value via
// encoding/json (which sorts map keys deterministically). Reusing an active or
// completed key with a different fingerprint returns ErrFingerprintMismatch to
// prevent accidental client key reuse across different requests.
//
// # Retention
//
// Guard implements lifecycle.Runner: Run periodically calls Store.Purge to
// delete expired records, and Shutdown stops the loop gracefully.
//
// # Writing a store
//
// A technology adapter implements Store over the database that
// transaction.Manager runs on:
//
//  1. Acquire commits on its own, outside any transaction ctx is in: run it
//     on transaction.Detach(ctx), which keeps the trace and the logger, never
//     on a ctx rebuilt from context.Background(). It atomically inserts a new
//     StatusInProgress record (or reclaims an expired record or expired
//     in-progress lease), checking
//     Fingerprint before returning AcquireCompleted, AcquireInProgress, or
//     taking over an expired in-progress lease (returning
//     ErrFingerprintMismatch on mismatch). Acquire must NOT treat an active
//     unexpired lease (StatusInProgress with LeaseUntil > Now) as expired even
//     if ExpiresAt <= Now.
//  2. Complete transitions StatusInProgress to StatusCompleted fenced by
//     Lease(Owner, Attempt), returning ErrLeaseLost otherwise. When ctx
//     carries an active transaction of the Store's database, Complete writes
//     in that transaction and holds the row lock until commit or rollback so a
//     concurrent Acquire cannot steal an expiring lease while commit is in
//     flight; in another database's transaction it returns
//     transaction.ErrForeignTransaction.
//  3. Release commits on its own like Acquire, and deletes a
//     StatusInProgress record fenced by Lease, returning ErrLeaseLost if
//     already completed or taken over.
//  4. Purge commits on its own like Acquire, and deletes records
//     whose ExpiresAt < before while preserving active unexpired leases
//     (StatusInProgress with LeaseUntil >= before).
//  5. Scope, Key, and Owner compare byte for byte, as Go compares strings:
//     values that differ only in letter case, trailing spaces, accents, or
//     Unicode normalization are different, and a Store that folds them
//     replays or blocks one request under another's key. Use a binary or
//     byte-order collation, such as utf8mb4_0900_bin in MySQL or "C" in
//     PostgreSQL, and return an error for a value the column cannot hold
//     exactly, such as one past its length limit, instead of cutting it.
//
// The adapter is done when idempotencytest.TestStore passes against it on a
// real database.
package idempotency
