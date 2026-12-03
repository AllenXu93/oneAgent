//go:build darwin || linux

package session

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

func (w *worker) takeLogged(text string) bool {
	w.logMu.Lock()
	defer w.logMu.Unlock()
	if w.logged[text] == 0 {
		return false
	}
	w.logged[text]--
	return true
}

func (w *worker) markLogged(text string) {
	w.logMu.Lock()
	defer w.logMu.Unlock()
	if w.logged == nil {
		w.logged = map[string]int{}
	}
	w.logged[text]++
}

func (w *worker) save(what string, change func(*Session)) {
	_, err := update(w.root, w.id, func(s *Session) error {
		change(s)
		return nil
	})
	if err != nil {
		fmt.Fprintln(w.stderr, what+":", err)
	}
}

// parsedEvent numbers a CLI event and skips those an earlier worker already wrote.
// Delta events are live-only: they belong to no transcript and take no Seq. They go to
// the hosts following this worker, if any.
func (w *worker) parsedEvent(event engine.Event) {
	switch event.Type {
	case engine.TypeAssistantDelta, engine.TypeThinkingDelta:
		w.logMu.Lock()
		event.Time = time.Now().UTC()
		event.Turn, event.TurnID = w.turn, w.turnID
		w.logMu.Unlock()
		w.publish(event)
		return
	}
	w.logMu.Lock()
	defer w.logMu.Unlock()
	if event.Type == engine.TypeError {
		w.lastParsedError = event.Text
	}
	w.seq++
	if w.seq <= w.skip {
		return
	}
	event.Seq = w.seq
	w.writeLocked(event)
}

// event writes an entry that does not come from parsing CLI output.
func (w *worker) event(event engine.Event) {
	w.logMu.Lock()
	defer w.logMu.Unlock()
	w.writeLocked(event)
}

// writeLocked appends to the transcript. A write failure must not end a running turn.
func (w *worker) writeLocked(event engine.Event) {
	// A driver's error event carries words, not the error value. Classify it as it
	// is written so every transcript, whichever driver produced it, lets a host
	// recognize a writer conflict without matching the CLI's phrasing.
	if event.Type == engine.TypeError && event.ErrorKind == "" {
		event.ErrorKind = engine.ErrorKindOfText(event.Text)
	}
	event.Time = time.Now().UTC()
	event.Turn, event.TurnID = w.turn, w.turnID
	data, err := json.Marshal(engine.Trim(event))
	if err != nil {
		fmt.Fprintln(w.stderr, "encode event:", err)
		return
	}
	if _, err = w.log.Write(append(data, '\n')); err != nil {
		fmt.Fprintln(w.stderr, "write event:", err)
		return
	}
	if event.StreamID != "" && (event.Type == engine.TypeAssistant || event.Type == engine.TypeThinking) {
		w.subMu.Lock()
		w.drafts = slices.DeleteFunc(w.drafts, func(draft engine.Event) bool { return draft.StreamID == event.StreamID })
		w.subMu.Unlock()
	}
}

func (w *worker) stop() {
	w.mu.Lock()
	w.stopping = true
	w.mu.Unlock()
	w.cancel()
}

// publish hands a delta to every follower that asked for its turn. A follower that
// cannot keep up loses deltas rather than stalling the CLI: they are live-only, and
// the complete event that follows replaces them.
func (w *worker) publish(event engine.Event) {
	w.subMu.Lock()
	defer w.subMu.Unlock()
	if event.StreamID != "" {
		if len(w.drafts) > 0 && w.drafts[0].TurnID != event.TurnID {
			w.drafts = nil
		}
		index := slices.IndexFunc(w.drafts, func(draft engine.Event) bool { return draft.StreamID == event.StreamID })
		if index < 0 {
			if len(w.drafts) >= 8 {
				w.drafts = w.drafts[1:]
			}
			snapshot := event
			snapshot.DeltaSnapshot = true
			snapshot.Text = snapshot.Text[:min(len(snapshot.Text), 32<<10)]
			w.drafts = append(w.drafts, snapshot)
		} else if remaining := 32<<10 - len(w.drafts[index].Text); remaining > 0 {
			w.drafts[index].Text += event.Text[:min(len(event.Text), remaining)]
		}
	}
	for sub := range w.subs {
		if sub.turnID != "" && sub.turnID != event.TurnID {
			continue
		}
		select {
		case sub.ch <- event:
		default:
		}
	}
}
