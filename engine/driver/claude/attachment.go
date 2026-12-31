package claude

import "encoding/json"

// Attachment is the delivered transcript row. Queue operations describe
// scheduling, including cancellations, and are never message sources.
type Attachment struct {
	Type, Filename string
	Prompt         json.RawMessage
	CommandMode    string
	Origin         *struct{ Kind string }
	HumanTurn      *bool
	IsMeta         bool
}

// Older transcripts omit both origin and humanTurn. Explicit non-human
// origins and task notifications never represent user input.
func (a Attachment) IsSteer() bool {
	return a.Type == "queued_command" && a.CommandMode == "prompt" && !a.IsMeta &&
		(a.Origin == nil || a.Origin.Kind == "human") && (a.HumanTurn == nil || *a.HumanTurn) &&
		len(a.Prompt) > 0
}
