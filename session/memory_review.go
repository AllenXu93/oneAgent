//go:build darwin || linux

package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/memory"
)

const MemoryReviewLabel = "oneagent.memory.review"
const memoryArchiveLabel = "oneagent.memory.archive"

func (s Session) autoArchiveReview() bool {
	return s.ForkedFrom != "" && s.NoTools && s.Labels[MemoryReviewLabel] != "" && s.Labels[memoryArchiveLabel] == "true"
}

// The worker owns the fork result even if the scheduler restarts. Never
// fall back to the resume ID, which belongs to the original conversation.
func archiveReview(ctx context.Context, s Session, nativeID string, env []string) error {
	if !s.autoArchiveReview() || nativeID == "" {
		return nil
	}
	// The fork has exited. Its managed metadata still describes the active
	// turn until the worker publishes the result below.
	child := Session{Engine: s.Engine, Binary: s.Binary, NativeID: nativeID, ForkedFrom: s.ForkedFrom}
	child.Env = s.Env
	return archiveNative(ctx, child, env, true)
}

// Use only the parent's actual engine, binary, model and workspace. No fallback
// to resume: resuming would write the review prompt into the source history.
func (m *Manager) ReviewMemory(ctx context.Context, r memory.ForkRequest) (memory.ForkResult, error) {
	var out memory.ForkResult
	parent, err := readSession(m.root, r.Session)
	if err != nil || parent.ID != r.Session || parent.Archived || parent.Labels[MemoryReviewLabel] != "" {
		return out, memory.ErrForkObsolete
	}
	if parent.Active != nil || len(parent.Queue) > 0 || parent.Status == StatusInProgress || parent.Status == StatusHeld || time.Since(parent.Updated) < r.Idle {
		return out, memory.ErrForkBusy
	}
	if parent.TurnID != r.Ticket.Turn || parent.Status != StatusCompleted || parent.Turns < r.Ticket.First {
		return out, memory.ErrForkObsolete
	}
	book, err := memory.OpenSession(m.root, parent.CWD, parent.Workspace)
	if err != nil || book.Key() != r.Scope {
		return out, memory.ErrForkObsolete
	}
	d, err := engine.Lookup(parent.Engine)
	if err != nil || !d.Capabilities().Fork || !d.Capabilities().NoTools || parent.NativeID == "" {
		return out, memory.ErrForkUnsupported
	}
	settings := parent.SessionSettings
	settings.NoTools, settings.Interactive, settings.Degrade = true, false, false
	settings.Labels = map[string]string{MemoryReviewLabel: parent.ID, memoryArchiveLabel: strconv.FormatBool(r.Archive)}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	child, err := m.Run(ctx, RunParams{Engine: parent.Engine, Bin: parent.Binary, CWD: parent.CWD, Resume: parent.NativeID, Fork: true, Settings: settings, Name: "记忆复盘", Turn: TurnSpec{Prompt: fmt.Sprintf(r.Prompt, parent.Turns-r.Ticket.First+1), Deadline: time.Now().Add(170 * time.Second)}})
	if err != nil {
		return out, errors.New("无法启动原 Agent 的无工具复盘分支")
	}
	if child.ID == parent.ID || child.ForkedFrom != parent.NativeID {
		return out, errors.New("复盘分支与来源不符")
	}
	result, err := m.WaitTurn(ctx, child.ID, child.TurnID)
	if err != nil || result.Status != StatusCompleted || result.NativeID == "" || result.NativeID == parent.NativeID {
		return out, errors.New("复盘分支未能独立完成，请检查原 Agent 登录与版本")
	}
	current, err := readSession(m.root, parent.ID)
	if err != nil || current.Archived || current.NativeID != parent.NativeID || current.TurnID != parent.TurnID || current.Active != nil || len(current.Queue) > 0 || !current.Updated.Equal(parent.Updated) {
		return out, memory.ErrForkObsolete
	}
	out.Output = result.Output
	out.Evidence, err = m.memoryEvidence(parent, r.Ticket.First)
	if err != nil {
		return out, errors.New("无法核对复盘所需的原始对话")
	}
	if log, e := m.Read(ctx, ReadParams{ID: child.ID, Raw: true}); e == nil {
		for _, event := range log.Events {
			if event.Type == engine.TypeUsage && event.Usage != nil && !event.Imported {
				out.CacheRead += event.Usage.CacheRead
			}
		}
	}
	return out, nil
}

// Keep only user text and the actual terminal replies. Imported messages,
// intermediate drafts, command output and failed turns are never evidence.
func (m *Manager) memoryEvidence(s Session, first int) ([]memory.Exchange, error) {
	results, err := readTurnResults(m.root, s.ID)
	if err != nil {
		return nil, err
	}
	dir, err := sessionDir(m.root, s.ID)
	if err != nil {
		return nil, err
	}
	reader, closeLog, err := workerLogReader(filepath.Join(dir, "events.jsonl"), 0)
	if err != nil {
		return nil, err
	}
	defer closeLog()
	byTurn := map[string]int{}
	var pairs []memory.Exchange
	for _, t := range results {
		if t.N < first || t.Status != StatusCompleted {
			continue
		}
		byTurn[t.ID] = len(pairs)
		pairs = append(pairs, memory.Exchange{Turn: t.ID, Answer: t.Output, Started: t.Started})
	}
	dec := json.NewDecoder(reader)
	for {
		var e struct {
			Type, Text string
			Turn       string `json:"turn_id"`
			Imported   bool
		}
		if err := dec.Decode(&e); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		if i, ok := byTurn[e.Turn]; ok && e.Type == engine.TypeUser && !e.Imported {
			pairs[i].User += e.Text + "\n"
		}
	}
	return pairs, nil
}
