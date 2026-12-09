// Package inbox provides a transactional inbox for deduplicating at-least-once
// integration messages inside the consumer's local database transaction. It is
// the consumer-side counterpart to github.com/go-jimu/components/event/outbox.
//
// Read by task:
//   - Deduplicating a message handler: "Usage", "Middleware".
//   - Operating retention cleanup: "Retention".
//   - Writing a Store adapter: "Writing a store".
//   - Choosing between Inbox and Reconciler/Idempotency: "When to use".
//
// # Usage
//
// One Inbox serves one database: its Store keeps processed (consumer,
// message_id) keys in that database, and Within runs inside a transaction of
// that database's transaction.Transactor:
//
//	duplicate, err := ib.Within(ctx, "notification.welcome", msg.ID(), func(txCtx context.Context) error {
//		// Repositories and event/outbox dispatches join txCtx.
//		return repo.Save(txCtx, state)
//	})
//
// When (consumer, messageID) is already recorded, Within returns (true, nil)
// without running fn. When fn returns an error, the transaction rolls back
// both the business writes and the inbox record, so a redelivery retries
// cleanly.
//
// When the caller already opened a transaction (for example inside an
// application use case), call JoinTx instead of Within to avoid nested
// transactions (transaction.ErrNested). On a duplicate it returns (true, nil),
// so the use case skips the writes it would make after JoinTx. The use case
// returns JoinTx's error from Within; "Repositories" in package transaction
// explains why.
//
// # Middleware
//
// Inbox.Middleware wraps a message.HandleFunc so every delivered message runs
// inside Inbox.Within(ctx, consumer, msg.ID(), ...). Give every message
// handler its own consumer name: message handlers of one Kind sharing a name
// deduplicate each other's messages away. A message without an ID fails with
// message.ErrPermanent, since it cannot be deduplicated. Wrap a message
// handler that writes through repositories directly; for a use case that
// opens its own Within, call JoinTx inside it instead.
//
// # Retention
//
// Inbox implements lifecycle.Runner: Run periodically calls Store.Purge to
// remove records older than WithRetention (7 days by default), and Shutdown
// stops the loop gracefully. Size WithRetention longer than the maximum broker
// redelivery window.
//
// # When to use
//
// Use Inbox when consuming integration messages whose side effects live in the
// local database (or emit follow-up outbox events) and cannot trivially be
// expressed as a version-checked reconciler. For synchronous RPC write
// endpoints that must replay cached responses or survive
// transaction.ErrOutcomeUnknown, use github.com/go-jimu/components/idempotency.
//
// # Writing a store
//
// A technology adapter implements Store over the database that
// transaction.Manager runs on:
//
//  1. Record writes through the adapter's transaction-bound session; outside a
//     transaction it returns transaction.ErrNoTransaction, and in another
//     database's transaction it returns transaction.ErrForeignTransaction.
//  2. Record enforces uniqueness on (consumer, message_id) atomically and
//     returns ErrDuplicate when the key already exists, leaving the active
//     transaction usable and committable (for example via INSERT ... ON
//     CONFLICT DO NOTHING in PostgreSQL or INSERT IGNORE in MySQL and checking
//     affected rows, rather than catching a unique-violation error that aborts
//     the transaction). Concurrent transactions recording the same (consumer,
//     message_id) must serialize so at most one commits while the other
//     receives ErrDuplicate or transaction.ErrConflict. Any other storage
//     failure is returned directly and must NOT wrap ErrDuplicate.
//  3. Purge deletes records with processed_at < before and returns the deleted
//     row count.
//  4. Record compares consumer and message ID byte for byte, as Go compares
//     strings: keys that differ only in letter case, trailing spaces,
//     accents, or Unicode normalization are different keys, and a Store that
//     folds them drops a message as a duplicate of another. Use a binary or
//     byte-order collation, such as utf8mb4_0900_bin in MySQL or "C" in
//     PostgreSQL, and return an error for a key the column cannot hold
//     exactly, such as one past its length limit, instead of cutting it.
//
// The adapter is done when inboxtest.TestStore passes against it on a real
// database.
package inbox
