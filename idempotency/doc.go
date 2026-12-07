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
// Guard orchestrates an idempotency Store. For a transactional write use case,
// wrap the use case with DoInTx (or ExecuteInTx for raw bytes):
//
//	fp, _ := idempotency.Fingerprint(cmd)
//	res, replayed, err := idempotency.DoInTx(ctx, guard, transactor, "user.create", key, fp,
//		func(txCtx context.Context) (CreateUserResult, error) {
//			// Aggregate writes and event/outbox dispatches join txCtx.
//			return createUser(txCtx, cmd)
//		},
//	)
//
// For non-transactional writes (such as calling an external payment API), use
// Do or Execute instead.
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
// DoInTx acquires the in-progress lease outside the write transaction, then
// calls Store.Complete inside the same transaction.Within as the business
// writes so business state and completion commit atomically.
//
// When Within fails with a known rollback error (such as validation failure or
// transaction.ErrConflict), Guard releases the in-progress record so the
// caller can retry immediately. When Within returns
// transaction.ErrOutcomeUnknown, Guard does NOT release the record: if the
// commit actually succeeded on the database, the next retry immediately
// replays the committed response; if it rolled back, the next retry reclaims
// it once the lease expires.
//
// # Fingerprints
//
// Fingerprint computes a canonical SHA-256 hex digest of a request value.
// Reusing an active or completed key with a different fingerprint returns
// ErrFingerprintMismatch to prevent accidental client key reuse across
// different requests.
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
//  1. Acquire atomically inserts a new StatusInProgress record (or reclaims an
//     expired record or expired in-progress lease), checking Fingerprint before
//     returning AcquireCompleted or AcquireInProgress (returning
//     ErrFingerprintMismatch on mismatch).
//  2. Complete transitions StatusInProgress to StatusCompleted fenced by
//     Lease(Owner, Attempt), returning ErrLeaseLost otherwise. When ctx
//     carries an active transaction of the Store's database, Complete writes
//     in that transaction; in another database's transaction it returns
//     transaction.ErrForeignTransaction.
//  3. Release deletes a StatusInProgress record fenced by Lease, returning
//     ErrLeaseLost if already completed or taken over.
//  4. Purge deletes records whose ExpiresAt < before.
//
// The adapter is done when idempotencytest.TestStore passes against it on a
// real database.
package idempotency
