//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

func legacyForkTarget(engineName, at string) engine.ForkTarget {
	if engineName == "agy" && strings.HasPrefix(at, store.AgyCopyPrefix) {
		return engine.ForkTarget{Kind: engine.ForkAfter, ID: strings.TrimPrefix(at, store.AgyCopyPrefix)}
	}
	if at == "" {
		return engine.ForkTarget{Kind: engine.ForkEnd}
	}
	return engine.ForkTarget{Kind: engine.ForkNative, ID: at}
}

// forkSession runs on the source machine for both local requests and queued commands.
func forkSession(ctx context.Context, c *Conversations, key, native string, target engine.ForkTarget, p session.RunParams) (session.Session, error) {
	driver, err := engine.Lookup(p.Engine)
	if err != nil {
		return session.Session{}, err
	}
	plan, err := engine.PlanFork(driver, target, func() (engine.ForkMessage, error) { return c.forkMessage(ctx, key, target.ID) })
	if err != nil {
		return session.Session{}, err
	}
	if plan.CopyThrough != "" {
		p, err = copyHistoryParams(ctx, c, key, plan.CopyThrough, p)
		if err != nil {
			return session.Session{}, err
		}
	} else if !plan.Fresh {
		if native == "" {
			return session.Session{}, errors.New("分支需要原生会话")
		}
		p.Resume, p.Fork, p.ForkAt = native, true, plan.NativeAt
	}
	return c.manager.Run(ctx, p)
}

// Resolve against canonical source data again: the UI may have been showing a stale turn.
func (c *Conversations) forkMessage(ctx context.Context, key, id string) (engine.ForkMessage, error) {
	t, err := c.Read(ctx, ConversationRead{ID: key, Raw: true})
	if err != nil {
		return engine.ForkMessage{}, err
	}
	turns := turnview.Build(engine.CanonicalizeWindow(t.Events), "", "")
	var found engine.ForkMessage
	for _, message := range turnview.ForkMessages(turns, t.Status == store.StatusInProgress) {
		if message.MessageID != id {
			continue
		}
		if found.MessageID != "" {
			return found, errors.New("所选消息位置不唯一")
		}
		found = message
	}
	if found.MessageID == "" {
		return found, errors.New("所选消息已变更或不存在")
	}
	return found, nil
}
