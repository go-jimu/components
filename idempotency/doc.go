// Package idempotency provides a write-side idempotency state machine for
// protecting commands and RPC endpoints against client retries, concurrent
// duplicate requests, and transaction.ErrOutcomeUnknown.
//
// Read by task:
//   - Protecting a transactional write use case: "Usage",
//     "Transactions and ErrOutcomeUnknown".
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
// For non-transactional writes (such as calling an external payment API), use
// Do or Execute outside any local transaction. fn's ctx ends no later than the
// lease. When the external call fails with an ambiguous outcome (such as a
// gateway timeout after the remote side may have applied the write), wrap the
// error with ErrOutcomeUnknown; an error after fn's ctx ended is treated the
// same way. Guard then keeps the lease held until it expires instead of
// releasing it for an immediate duplicate execution. Once the lease expires a
// retry runs fn again, so also pass the idempotency key to the external API
// when it supports one. In Do, a response that fails to encode after fn
// succeeded is reported as ErrOutcomeUnknown for the same reason.
//
// Do and DoWithin encode Res as JSON for the replay snapshot; for protobuf or
// custom binary payloads, use ExecuteWithin or Execute directly and compute
// deterministic fingerprints with FingerprintBytes (for example with
// proto.MarshalOptions{Deterministic: true}).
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
// # Transactions and ErrOutcomeUnknown
//
// DoWithin acquires the in-progress lease outside the write transaction, then
// calls Store.Complete inside the same Within of the Guard's Transactor as the
// business writes so business state and completion commit atomically.
//
// When Within fails with a known rollback error (such as validation failure or
// transaction.ErrConflict) or panics before commit begins, Guard releases the
// in-progress record so the caller can retry immediately. When Within returns
// ErrOutcomeUnknown (transaction.ErrOutcomeUnknown), Guard does NOT release
// the record: if the
// commit actually succeeded on the database, the next retry immediately
// replays the committed response; if it rolled back, the next retry reclaims
// it once the lease expires.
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
//  1. Acquire runs outside any caller transaction on ctx (on the store's own
//     connection pool) and atomically inserts a new StatusInProgress record (or
//     reclaims an expired record or expired in-progress lease), checking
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
//  3. Release runs outside any caller transaction on ctx and deletes a
//     StatusInProgress record fenced by Lease, returning ErrLeaseLost if
//     already completed or taken over.
//  4. Purge runs outside any caller transaction on ctx and deletes records
//     whose ExpiresAt < before while preserving active unexpired leases
//     (StatusInProgress with LeaseUntil >= before).
//
// The adapter is done when idempotencytest.TestStore passes against it on a
// real database.
package idempotency
