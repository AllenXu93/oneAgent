//go:build darwin || linux

package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// Conversation identifies one native conversation and all its managed runs.
type Conversation struct {
	ID      string
	Ref     store.Ref
	Managed []Session
}

// Conversation resolves a conversation ID or a legacy managed ID to the same
// conversation. A conversation started by oneAgent keeps its first managed ID,
// even before the engine reports a native ID. Adopting a native conversation
// keeps the original engine-qualified ID.
func (m *Manager) Conversation(ctx context.Context, id string) (Conversation, error) {
	if err := ctx.Err(); err != nil {
		return Conversation{}, err
	}
	var ref store.Ref
	var requested string
	if store.IsLocalRef(id) {
		parsed, err := store.ParseLocalRef(id)
		if err != nil {
			return Conversation{}, err
		}
		ref = parsed
	} else {
		run, err := m.inspect(id)
		if err != nil {
			return Conversation{}, err
		}
		if run.NativeID == "" {
			return Conversation{ID: id, Managed: []Session{run}}, nil
		}
		ref = store.Ref{Engine: run.Engine, NativeID: run.NativeID}
		requested = run.ID
	}
	managed, err := m.conversationRuns(ref)
	if err != nil {
		return Conversation{}, err
	}
	c := Conversation{ID: ref.Engine + ":" + ref.NativeID, Ref: ref}
	for _, s := range managed {
		if s.ResumedFrom == "" {
			if requested != "" && hasRun(c.Managed, requested) {
				break
			}
			c.ID, c.Managed = s.ID, nil
		}
		c.Managed = append(c.Managed, s)
	}
	if len(c.Managed) > 0 {
		last := len(c.Managed) - 1
		run := c.Managed[last]
		if run.Status == StatusInProgress || run.Status == StatusHeld {
			checked, err := m.inspect(run.ID)
			if err != nil {
				return c, err
			}
			c.Managed[last] = checked
		}
	}
	return c, nil
}

func (m *Manager) conversationRuns(ref store.Ref) ([]Session, error) {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return nil, err
	}
	var runs []Session
	for _, entry := range entries {
		if !validID.MatchString(entry.Name()) {
			continue
		}
		run, err := readSession(m.root, entry.Name())
		if errors.Is(err, ErrNotFound) {
			// The manager may be publishing a new session directory.
			continue
		}
		if err != nil {
			return nil, err
		}
		if run.Engine == ref.Engine && run.NativeID == ref.NativeID {
			runs = append(runs, run)
		}
	}
	slices.SortFunc(runs, func(a, b Session) int {
		if order := a.Created.Compare(b.Created); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return runs, nil
}

// ManagedConversationID resolves a public ID to its current managed run. Explicit
// legacy run IDs can still address their original run.
func (m *Manager) ManagedConversationID(ctx context.Context, id string) (string, error) {
	c, err := m.Conversation(ctx, id)
	if err != nil {
		return "", err
	}
	if len(c.Managed) == 0 {
		return "", fail(ErrNotFound, "session %s has no managed run", id)
	}
	if !store.IsLocalRef(id) && id != c.ID {
		return id, nil
	}
	return c.Managed[len(c.Managed)-1].ID, nil
}

func hasRun(runs []Session, id string) bool {
	for _, run := range runs {
		if run.ID == id {
			return true
		}
	}
	return false
}

func conversationIDs(managed []Session) map[string]string {
	ids := make(map[string]string, len(managed))
	byNative := map[store.Ref]string{}
	for _, s := range managed {
		ref := store.Ref{Engine: s.Engine, NativeID: s.NativeID}
		id := byNative[ref]
		switch {
		case s.NativeID == "" || s.ResumedFrom == "":
			id = s.ID
		case id == "":
			id = ref.Engine + ":" + ref.NativeID
		}
		if s.NativeID != "" {
			byNative[ref] = id
		}
		ids[s.ID] = id
	}
	return ids
}

// WorkerEvents reads the worker's complete events with their end positions.
func (m *Manager) WorkerEvents(id string, after int64) ([]engine.Event, []int64, error) {
	dir, err := sessionDir(m.root, id)
	if err != nil {
		return nil, nil, err
	}
	return readTail(filepath.Join(dir, "events.jsonl"), after)
}

// DaemonSocket locates the local API in the same private runtime directory as workers.
func (m *Manager) DaemonSocket() (string, error) {
	return DaemonSocket(m.root)
}

// DaemonSocket locates the local daemon's API socket for root in the same private
// runtime directory as workers.
func DaemonSocket(root string) (string, error) {
	dir, err := socketRuntimeDir(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "daemon.sock"), nil
}

// ExistingDaemonSocket resolves the daemon socket without preparing the state directory.
func ExistingDaemonSocket(root string) (string, error) {
	if err := checkPrivateDir(root, "state"); err != nil {
		return "", err
	}
	dir, err := readSocketRoot(filepath.Join(root, "socket-root"))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "daemon.sock"), nil
}
