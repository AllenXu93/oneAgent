package view

import (
	"context"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/pricing"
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
	if s.Remote || s.NativeID == "" || (s.Engine != "codex" && s.Engine != "claude" && s.Engine != "agy") {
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

func sameContextModel(engineID, a, b string) bool {
	if a == b || a == "" || b == "" {
		return true
	}
	if engineID != "agy" {
		return false
	}
	strip := func(name string) string {
		for _, suffix := range []string{"-low", "-medium", "-high", "-xhigh", "-max"} {
			if base, ok := strings.CutSuffix(name, suffix); ok {
				return base
			}
		}
		return name
	}
	return strip(a) == strip(b)
}

func (b *sessionToolbox) contextSample(d *model.Detail) (engine.ContextSnapshot, time.Time, bool) {
	sample, at, hint := b.reportedContext(d)
	if sample.Window == 0 {
		modelID := homeFirstText(sample.Model, d.Session.Model)
		sample.Window = contextWindowHint(d.Session.Engine, modelID)
		hint = sample.Window > 0
	}
	return sample, at, hint
}

// For display only. The CLI can reserve part of the advertised capacity or
// negotiate a smaller window. Never feed a hint back into usage or compaction.
func contextWindowHint(driver, modelID string) int64 {
	r, ok := pricing.PriceForModel(modelID)
	if !ok {
		return 0
	}
	switch r.Model {
	case "gemini-helium", "gemini-4-neon", "gemini-4-carbon", "gemini-4-argon", "gemini-4-hydrogen":
		// Antigravity's client budget differs from the Gemini API maximum.
		if driver == "agy" {
			return 512_000
		}
	case "gpt-6.3-astra", "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.1-terra", "gpt-6-luna":
		return 1_050_000
	case "deepseek-v4-flash", "deepseek-v4-pro":
		return 1_000_000
	}
	return 0
}

func (b *sessionToolbox) reportedContext(d *model.Detail) (engine.ContextSnapshot, time.Time, bool) {
	info := b.inventory()
	current := d.Context
	// Prefer a measured window over a model suffix, including when the
	// transcript arrives just after the worker's result for the same call.
	if info.Sample.Tokens > 0 && (d.ContextAt.IsZero() || !info.At.Before(d.ContextAt)) {
		if current.Window > 0 && (info.WindowHint || info.Sample.Window == 0) && sameContextModel(d.Session.Engine, current.Model, info.Sample.Model) {
			info.Sample.Window, info.WindowHint = current.Window, false
		}
		return info.Sample, info.At, info.WindowHint
	}
	// ACP and SQLite timestamp the same sample at different points in the call.
	if d.Session.Engine == "agy" && current.Tokens > 0 && current.Tokens == info.Sample.Tokens &&
		current.Window > 0 && current.Window == info.Sample.Window && d.ContextAt.Sub(info.At) <= 5*time.Second &&
		current.Model != "" && info.Sample.Model != "" && sameContextModel("agy", current.Model, info.Sample.Model) {
		return current, info.At, false
	}
	if current.Window == 0 && info.Sample.Window > 0 && sameContextModel(d.Session.Engine, homeFirstText(current.Model, d.Session.Model), info.Sample.Model) {
		if d.Session.Engine == "agy" && current.Tokens > 0 && info.Sample.Tokens > 0 && info.Text != (engine.ContextText{}) && d.ContextAt.Sub(info.At) <= 5*time.Second {
			return info.Sample, info.At, info.WindowHint
		}
		current.Window = info.Sample.Window
		return current, d.ContextAt, info.WindowHint
	}
	return current, d.ContextAt, false
}
