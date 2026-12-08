package observe

// Canonical snake_case attribute keys shared across logging and observation
// hooks. See "Attributes".
const (
	AttrComponent      = "component"
	AttrOperation      = "operation"
	AttrOutcome        = "outcome"
	AttrElapsedMS      = "elapsed_ms"
	AttrAttempt        = "attempt"
	AttrFinal          = "final"
	AttrKind           = "kind"
	AttrKey            = "key"
	AttrID             = "id"
	AttrHandler        = "handler"
	AttrEventKind      = "event_kind"
	AttrEventKey       = "event_key"
	AttrEventHandler   = "event_handler"
	AttrMessageKind    = "message_kind"
	AttrMessageID      = "message_id"
	AttrMessageKey     = "message_key"
	AttrTaskKind       = "task_kind"
	AttrTaskID         = "task_id"
	AttrQueue          = "queue"
	AttrRecordID       = "record_id"
	AttrConsumer       = "consumer"
	AttrScope          = "scope"
	AttrIdempotencyKey = "idempotency_key"
)

// AttrKeys names the canonical attribute of each Operation field whose name
// depends on Operation.Component. The other fields have one name each:
// AttrComponent, AttrOperation (Action), AttrQueue, AttrScope, and
// AttrAttempt. See "Attributes".
type AttrKeys struct {
	Kind    string
	Key     string
	ID      string
	Handler string
}

// AttrKeys returns the canonical attribute names of op's fields for
// op.Component, and AttrKind, AttrKey, AttrID, and AttrHandler for a
// component the table in "Attributes" does not list.
func (op Operation) AttrKeys() AttrKeys {
	switch op.Component {
	case ComponentEventInmem, ComponentEventOutbox:
		return AttrKeys{Kind: AttrEventKind, Key: AttrEventKey, ID: AttrRecordID, Handler: AttrEventHandler}
	case ComponentMessage, ComponentMessageInbox:
		return AttrKeys{Kind: AttrMessageKind, Key: AttrMessageKey, ID: AttrMessageID, Handler: AttrConsumer}
	case ComponentTask:
		return AttrKeys{Kind: AttrTaskKind, Key: AttrKey, ID: AttrTaskID, Handler: AttrHandler}
	case ComponentIdempotency:
		return AttrKeys{Kind: AttrKind, Key: AttrIdempotencyKey, ID: AttrID, Handler: AttrHandler}
	default:
		return AttrKeys{Kind: AttrKind, Key: AttrKey, ID: AttrID, Handler: AttrHandler}
	}
}
