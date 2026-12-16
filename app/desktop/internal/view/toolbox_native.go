package view

import (
	"context"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

type nativeContext struct {
	id, attached  string
	reader        engine.TranscriptContext
	data          engine.ContextInventory
	cancel        context.CancelFunc
	next, updated time.Time
}

func (b *sessionToolbox) stopContext() {
	if b.native != nil && b.native.cancel != nil {
		b.native.cancel()
	}
	b.native = nil
}

func (b *sessionToolbox) refreshContext(a *App, c *ui.Context, s model.Session) {
	if b.native != nil && b.native.id != s.NativeID {
		b.stopContext()
	}
	if s.Remote || s.NativeID == "" || (s.Engine != "codex" && s.Engine != "claude") {
		return
	}
	if b.native == nil {
		b.native = &nativeContext{id: s.NativeID}
	}
	n := b.native
	if n.cancel != nil {
		return
	}
	if wait := time.Until(n.next); wait > 0 {
		if b.open || s.Active || !s.Updated.Equal(n.updated) {
			c.After(wait)
		}
		return
	}
	if !n.next.IsZero() && !b.open && !s.Active && n.updated.Equal(s.Updated) {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	n.cancel, n.updated = cancel, s.Updated
	a.resultTask(ctx, func(ctx context.Context) {
		defer cancel()
		data := n.reader.Refresh(ctx, s.Engine, s.NativeID)
		attached := n.reader.AttachedWorktree()
		a.onMain(func() {
			if b.native != n {
				return
			}
			n.cancel = nil
			n.data, n.attached = data, attached
			n.next = time.Now().Add(5 * time.Second)
			b.sections = nil
			a.invalidate()
		})
	})
}

func (b *sessionToolbox) inventory() engine.ContextInventory {
	if b.native != nil {
		return b.native.data
	}
	return engine.ContextInventory{}
}

func (b *sessionToolbox) contextSample(d *model.Detail) (engine.ContextSnapshot, time.Time, bool) {
	info := b.inventory()
	current := d.Context
	// Prefer a measured window over a model suffix, including when the
	// transcript arrives just after the worker's result for the same call.
	if info.Sample.Tokens > 0 && (d.ContextAt.IsZero() || info.At.After(d.ContextAt)) {
		if current.Window > 0 && (info.WindowHint || info.Sample.Window == 0) && current.Model == info.Sample.Model {
			info.Sample.Window, info.WindowHint = current.Window, false
		}
		return info.Sample, info.At, info.WindowHint
	}
	if current.Tokens > 0 && current.Window == 0 && info.Sample.Window > 0 && (current.Model == info.Sample.Model || current.Tokens == info.Sample.Tokens) {
		current.Window = info.Sample.Window
		return current, d.ContextAt, info.WindowHint
	}
	return current, d.ContextAt, false
}
