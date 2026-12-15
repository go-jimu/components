// Package sweep runs one pass over the items persisted state lists as due,
// each in isolation.
//
// Read by task:
//   - Handling every item a query lists as due, such as orders past their
//     deadline or credentials due for renewal: "Sweeps".
//   - Deciding between a sweep and a task for each item: "When to use".
//   - Reading what a sweep returns: "Failures".
//
// # Sweeps
//
// Each calls due once, then work for each item it listed. An item's failure
// stays with that item: the others still run, and Each returns every failure
// together when it is done. WithConcurrency bounds how many items run at
// once, one by default; Each returns after every work call it started has
// returned. When ctx ends, Each starts no further item and returns ctx's
// error joined with the failures so far.
//
// A sweep keeps no record of its own. The persisted state due reads is the
// record of the items left, which holds only when the caller meets three
// conditions that Each cannot check:
//
//   - work takes its item out of what due lists, in the transaction that
//     commits the item's change. An item that fails for good records that
//     in its state too, or due lists it on every sweep.
//   - work is idempotent. Two sweeps can overlap, across processes or when
//     one outlasts its schedule, and both may run the same item.
//   - the sweep runs again: on a schedule, or from an event handler, a
//     message handler or a task that is retried until it succeeds. An item
//     a sweep failed, skipped or never listed is handled by a later one.
//
// due bounds what it lists, such as with a LIMIT, so one sweep is bounded
// and the next handles the rest.
//
// # When to use
//
// Use a sweep when the items are rows of the caller's own state and
// handling one changes the row so that due stops listing it. Enqueue a task
// for each item instead when nothing persisted says which items are left,
// as with the items of one request or one event; when an item needs its own
// backoff, retry limit or dead letter; or when due cannot tell a handled
// item from an unhandled one.
//
// # Failures
//
// Each returns due's error as it is, without calling work. When work failed
// for some items it returns a *Failures, which holds how many items due
// listed and each failed item's error, in the order due listed them;
// errors.Is and errors.As reach each of them. work names its item in the
// error it returns. A caller that runs on a schedule usually logs a
// *Failures and returns nil, since the next sweep lists the failed items
// again, and returns any other error.
package sweep
