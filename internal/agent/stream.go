package agent

// EventType is what kind of progress the agent is reporting.
type EventType string

const (
	EventText      EventType = "text"
	EventToolStart EventType = "tool_start"
	EventToolEnd   EventType = "tool_end"
	EventDone      EventType = "done"
	EventError     EventType = "error"
)

// Event is emitted during a Worker.Stream run.
type Event struct {
	Type     EventType
	Text     string
	ToolName string
	Status   string
	Err      error
}

// EventHandler is called for every event. Return non-nil to abort.
type EventHandler func(Event) error