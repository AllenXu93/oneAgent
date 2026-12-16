//go:build darwin || linux

package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// BTWParentLabel is a native parent ID, scoped to the machine and engine.
const BTWParentLabel = "oneagent.btw.parent"

type Aside struct{ Engine, CWD, NativeID, ManagedID, Model, Effort, Question string }

// Keep side-question guidance in the new user message, after the forked
// history. Replacing the system prompt would change the shared prefix.
const asideContext = "This is a side conversation. Answer the new request using the history as context. Do not continue pending work from the parent. The working directory is shared with the parent. Only modify files or perform external actions when the new request asks for them."

func (m *Manager) asideSettings(ctx context.Context, p Aside) (SessionSettings, error) {
	settings := SessionSettings{Model: p.Model, Effort: p.Effort, Labels: map[string]string{BTWParentLabel: p.NativeID}}
	if p.ManagedID != "" {
		parent, err := m.Get(ctx, p.ManagedID)
		if err != nil {
			return SessionSettings{}, err
		}
		if parent.Engine != p.Engine || parent.NativeID != p.NativeID {
			return SessionSettings{}, errors.New("主会话已变更，请重新打开会话")
		}
		// Preserve configured defaults. A reported model name can omit the
		// provider prefix and must not replace the parent's requested model.
		settings.Model, settings.Effort = parent.Model, parent.Effort
		settings.SystemPrompt, settings.WorkspaceRules = parent.SystemPrompt, parent.WorkspaceRules
		settings.NoTools, settings.Interactive = parent.NoTools, parent.Interactive
		settings.ToolTimeout, settings.Degrade = parent.ToolTimeout, parent.Degrade
	}
	return settings, nil
}

// AnswerAside branches at the native end, even during a running parent turn.
// Only the new turn's result can supply the answer or be cancelled.
func (m *Manager) AnswerAside(ctx context.Context, p Aside, publish func(string)) (string, error) {
	question := strings.TrimSpace(p.Question)
	if question == "" {
		return "", errors.New("请填写临时问题")
	}
	if p.NativeID == "" {
		return "", errors.New("主会话尚未生成原生会话 ID，暂时无法分叉")
	}
	driver, err := engine.Lookup(p.Engine)
	if err != nil {
		return "", err
	}
	if !driver.Capabilities().Fork {
		return "", fmt.Errorf("%s 不支持原生分叉提问", driver.DisplayName())
	}
	settings, err := m.asideSettings(ctx, p)
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(question, "\n")
	name := []rune(strings.TrimSpace(line))
	if len(name) > 60 {
		name = append(name[:60], '…')
	}
	started, err := m.Run(ctx, RunParams{Resume: p.NativeID, Fork: true,
		Engine: p.Engine, CWD: p.CWD, Name: string(name),
		Settings: settings,
		Turn:     TurnSpec{Prompt: question, Deadline: time.Now().Add(2 * time.Minute)},
	})
	if err != nil {
		return "", err
	}
	if publish != nil {
		publish(started.ID)
		defer publish(started.ID)
	}
	result, err := m.WaitTurn(ctx, started.ID, started.TurnID)
	if err != nil {
		if ctx.Err() != nil {
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = m.Cancel(stop, started.ID, started.TurnID)
		}
		return "", err
	}
	if result.Error != "" {
		return "", errors.New(result.Error)
	}
	if result.Status != StatusCompleted || strings.TrimSpace(result.Output) == "" {
		return "", errors.New("临时提问未完成")
	}
	return strings.TrimSpace(result.Output), nil
}
