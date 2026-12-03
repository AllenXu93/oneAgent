package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const codexForkPrefix = "codex-turn:"

type codexForkResponse struct {
	Model  string `json:"model"`
	Thread struct {
		ID string `json:"id"`
	} `json:"thread"`
}

func (r codexForkResponse) newID(source string) (string, error) {
	id := strings.TrimSpace(r.Thread.ID)
	if id == "" || strings.EqualFold(id, strings.TrimSpace(source)) {
		return "", errors.New("codex thread/fork did not return a new thread ID; original conversation was not resumed")
	}
	return id, nil
}

// adoptForkReply observes both replayed and newly arriving fork responses.
// Notifications cannot establish identity: this transport also carries source
// and subagent threads, and a fork must never assume it owns either.
func (t *codexTurn) adoptForkReply(in rpcIncoming) {
	if !t.adopting || t.forkSource == "" || in.callID != codexForkRequestID {
		return
	}
	var forked codexForkResponse
	var err error
	if in.err != nil {
		err = in.err
	} else {
		err = json.Unmarshal(in.result, &forked)
	}
	var id string
	if err == nil {
		id, err = forked.newID(t.forkSource)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.status != "" {
		return
	}
	if err != nil {
		t.status, t.failure = "failed", err.Error()
		t.doneOnce.Do(func() { close(t.done) })
		return
	}
	if t.threadID == id {
		return
	}
	if t.threadID != "" {
		t.status, t.failure = "failed", "codex fork replay changed the new thread ID"
		t.doneOnce.Do(func() { close(t.done) })
		return
	}
	t.threadID, t.model = id, forked.Model
	t.sink.NativeID(id)
}

// CodexForkPoint names an inclusive native turn boundary. It returns empty for
// invalid IDs so a message without a reliable boundary cannot offer a fork.
func CodexForkPoint(turnID string) string {
	if !codexTurnUUID(turnID) {
		return ""
	}
	return codexForkPrefix + turnID
}

// ParseCodexForkPoint accepts only Codex turn references, never Claude message
// IDs or oneAgent's own turn IDs.
func ParseCodexForkPoint(at string) (string, bool) {
	id, ok := strings.CutPrefix(at, codexForkPrefix)
	return id, ok && codexTurnUUID(id)
}

func codexTurnUUID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, c := range []byte(id) {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func (d codexDriver) PlanFork(target ForkTarget, lookup ForkLookup) (ForkPlan, error) {
	switch target.Kind {
	case ForkBefore:
		return ForkPlan{}, fmt.Errorf("%w: Codex cannot fork before a prompt", ErrUnsupported)
	case ForkAfter:
		m, err := lookup()
		if err != nil {
			return ForkPlan{}, err
		}
		if m.Role != TypeAssistant || !m.Final || !m.Completed {
			return ForkPlan{}, fmt.Errorf("%w: Codex requires a completed final reply", ErrUnsupported)
		}
		if _, ok := ParseCodexForkPoint(m.NativeID); !ok {
			return ForkPlan{}, fmt.Errorf("%w: missing Codex turn checkpoint", ErrUnsupported)
		}
		return ForkPlan{NativeAt: m.NativeID, CompletedOnly: true}, nil
	default:
		return nativeFork(d.Capabilities(), target, lookup)
	}
}
