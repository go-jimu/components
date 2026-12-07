package observe

// Canonical snake_case attribute keys shared across logging and observation
// hooks. See "Attributes".
const (
	AttrComponent    = "component"
	AttrOperation    = "operation"
	AttrOutcome      = "outcome"
	AttrElapsedMS    = "elapsed_ms"
	AttrAttempt      = "attempt"
	AttrFinal        = "final"
	AttrEventKind    = "event_kind"
	AttrEventKey     = "event_key"
	AttrEventHandler = "event_handler"
	AttrMessageKind  = "message_kind"
	AttrMessageID    = "message_id"
	AttrMessageKey   = "message_key"
	AttrTaskKind     = "task_kind"
	AttrTaskID       = "task_id"
	AttrQueue        = "queue"
	AttrRecordID     = "record_id"
	AttrConsumer     = "consumer"
	AttrScope        = "scope"
)
