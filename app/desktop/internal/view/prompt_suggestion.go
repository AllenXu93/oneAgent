package view

import (
	"context"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

type promptSuggestion struct {
	key, turnID, text string
	cancel            context.CancelFunc
}

func (a *App) wantSuggestion(s model.Session, text string) bool {
	return a.display.Behavior.PromptSuggestions && !s.Remote && s.ParentThreadID == "" && !s.BTW &&
		engine.CapabilitiesOf(s.Engine).PromptSuggestions && strings.TrimSpace(text) != "" &&
		!strings.HasPrefix(strings.TrimSpace(text), "/")
}

func (a *App) suggestionEligible(key string) bool {
	return key != "" && a.selected == key && a.display.Behavior.PromptSuggestions &&
		a.draft == "" && len(a.attachments) == 0 && len(a.quotes) == 0 &&
		a.settings == nil && a.newChat == nil && a.board == nil && a.assistant == nil && a.recap == nil &&
		a.reviews.key != key && a.reviews.picker == nil && a.reviews.overview.NativeID == "" &&
		a.sendErr == "" && len(a.failedSends[key]) == 0
}

func (a *App) dismissSuggestion() {
	if p := a.suggestion; p != nil {
		a.suggestion = nil
		p.cancel()
	}
}

// Subscribe only after a send receipt from this window. Opening a transcript,
// reconnecting a feed or observing another window's turn never requests a sample.
func (a *App) followSuggestion(key, turnID string) {
	src, ok := a.src.(interface {
		PromptSuggestion(context.Context, string, string) (string, error)
	})
	if !ok || turnID == "" || !a.suggestionEligible(key) {
		return
	}
	a.dismissSuggestion()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	p := &promptSuggestion{key: key, turnID: turnID, cancel: cancel}
	a.suggestion = p
	a.background(func() {
		defer cancel()
		text, err := src.PromptSuggestion(ctx, key, turnID)
		a.onMain(func() {
			if a.suggestion != p {
				return
			}
			if err != nil || text == "" || !a.suggestionEligible(key) {
				a.dismissSuggestion()
				return
			}
			p.text = text
			a.invalidate()
		})
	})
}

// The suggestion and the transcript travel independently. Wait for the same
// completed turn on screen, and check it again at the moment of acceptance.
func (a *App) visibleSuggestion() string {
	p, d := a.suggestion, a.detail
	if p == nil || p.text == "" || d == nil || !a.suggestionEligible(p.key) ||
		d.Session.Key != p.key || d.Session.Active || d.Session.Status != "completed" ||
		len(d.Turns) == 0 || len(d.Actions) != 0 || len(a.pendings(p.key)) > 0 || a.inflight[p.key] {
		return ""
	}
	last := d.Turns[len(d.Turns)-1]
	if last.ID != p.turnID && last.Key != "id:"+p.turnID {
		return ""
	}
	return p.text
}

func (a *App) suggestionKey(k ui.TextKey) bool {
	if a.suggestion == nil || k.Mods != 0 || (k.Key != ui.KeyTab && k.Key != ui.KeyEscape) ||
		k.Text() != "" || a.pickOpen != "" {
		return false
	}
	text := a.visibleSuggestion()
	if text == "" {
		return false
	}
	a.dismissSuggestion()
	if k.Key == ui.KeyTab {
		k.SetText(text)
		a.draft = text
		a.markEditing(a.selected)
	}
	a.invalidate()
	return true
}
