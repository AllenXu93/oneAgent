package streamproto

import (
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
)

const (
	MaxDraftStreams = 8
	MaxDraftText    = 8 << 10
	draftCheckpoint = 32
)

// DraftState belongs to one subscription on one connection. A snapshot
// establishes the ordered stream set. A patch appends to those same slots.
type DraftState struct {
	Events []engine.Event
	seq    uint64
}

// Encode compares against the last frame sent, not the last upstream update:
// slow readers and the daemon may both coalesce intermediate snapshots.
func (previous DraftState) Encode(msg Message) (Message, DraftState) {
	next := DraftState{Events: slices.Clone(msg.Events), seq: previous.seq + 1}
	msg.DraftSeq = next.seq
	if len(msg.Events) == 0 {
		return msg, DraftState{}
	}
	if previous.seq%draftCheckpoint == 0 || len(previous.Events) != len(msg.Events) {
		return msg, next
	}
	suffixes := make([]string, len(msg.Events))
	for i, current := range msg.Events {
		old := previous.Events[i]
		suffix, ok := strings.CutPrefix(current.Text, old.Text)
		old.Text, current.Text = "", ""
		if !ok || !reflect.DeepEqual(old, current) {
			return msg, next
		}
		suffixes[i] = suffix
	}
	msg.DraftBase = previous.seq
	msg.Appends = suffixes
	msg.Events = nil
	return msg, next
}

// Apply never changes an already delivered snapshot. A gap is fatal to the
// connection: reconnecting starts every subscription with a full snapshot.
func (previous DraftState) Apply(msg Message) (DraftState, error) {
	if msg.DraftSeq == 0 {
		return DraftState{}, errors.New("missing draft sequence")
	}
	if msg.DraftBase == 0 {
		if len(msg.Appends) != 0 || len(msg.Events) > MaxDraftStreams {
			return DraftState{}, errors.New("invalid draft snapshot")
		}
		if len(msg.Events) == 0 {
			return DraftState{}, nil
		}
		for _, e := range msg.Events {
			if len(e.Text) > MaxDraftText || e.StreamID == "" || (e.Type != engine.TypeAssistantDelta && e.Type != engine.TypeThinkingDelta) {
				return DraftState{}, errors.New("invalid draft stream")
			}
		}
		return DraftState{Events: slices.Clone(msg.Events), seq: msg.DraftSeq}, nil
	}
	if msg.DraftBase != previous.seq || msg.DraftSeq != previous.seq+1 || len(msg.Events) != 0 || len(msg.Appends) != len(previous.Events) {
		return DraftState{}, errors.New("draft base mismatch")
	}
	next := DraftState{Events: slices.Clone(previous.Events), seq: msg.DraftSeq}
	for i, suffix := range msg.Appends {
		if len(next.Events[i].Text)+len(suffix) > MaxDraftText {
			return DraftState{}, errors.New("draft exceeds text limit")
		}
		next.Events[i].Text += suffix
	}
	return next, nil
}
