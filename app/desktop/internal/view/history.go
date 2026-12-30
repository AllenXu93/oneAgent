package view

import "strings"

// promptHistory is one session's sent prompts and where the user is browsing
// them. at is -1 while composing; saved is the draft that was in the composer
// when browsing began, put back when Down passes the newest prompt.
type promptHistory struct {
	items []string
	at    int
	saved string
	// shown is the text the composer last reported. Typing replaces the bound
	// draft, which no key callback reports, so the view compares the two to
	// know the user has taken over the input.
	shown string
	// caret is the selection offset the last frame reported, or -1 when the
	// next frame should record one. A click moves it without a key event.
	caret int
	// editing says the composer has been used since it was last empty after a
	// send or after a session opened with no draft. While it is set, Up and
	// Down belong to the caret: replacing what someone is writing is never
	// helpful, even when the caret is on the first line.
	editing bool
}

// rememberPrompt records a message this window sent, so Up can bring it back.
// A send clears the composer, which is the start of a fresh, untouched input.
func (a *App) rememberPrompt(key, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	h := a.history[key]
	if h == nil {
		h = &promptHistory{at: -1}
		a.history[key] = h
	}
	if len(h.items) == 0 || h.items[len(h.items)-1] != text {
		h.items = append(h.items, text)
	}
	h.at, h.saved, h.shown, h.caret = -1, "", "", -1
	h.editing = false
}

// promptList is what Up walks: the session's own user messages from its
// transcript, oldest first, then prompts this window sent that the transcript
// has not caught up with. So a message typed in the CLI, or in an earlier run
// of the app, is history too, not only this run's.
func (a *App) promptList(key string) []string {
	var out []string
	add := func(text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		if len(out) == 0 || out[len(out)-1] != text {
			out = append(out, text)
		}
	}
	if d := a.details[key]; d != nil {
		for _, t := range d.Turns {
			add(userPrompt(d.Session.Engine, t))
		}
	}
	if h := a.history[key]; h != nil {
		seen := make(map[string]bool, len(out))
		for _, text := range out {
			seen[text] = true
		}
		for _, text := range h.items {
			if !seen[text] {
				seen[text] = true
				add(text)
			}
		}
	}
	return out
}

// browsingHistory reports whether the composer is stepping through history
// rather than editing.
func (a *App) browsingHistory(key string) bool {
	h := a.history[key]
	return h != nil && h.at >= 0
}

// canBrowseHistory reports whether Up may start walking the history: the
// composer is untouched and empty. Once it has been edited, the arrows move
// the caret until a send (or another session with no draft) leaves the input
// fresh again.
func (a *App) canBrowseHistory(key string) bool {
	if strings.TrimSpace(a.draft) != "" || len(a.attachments) > 0 {
		return false
	}
	h := a.history[key]
	return h == nil || !h.editing
}

// resetComposer marks a session's composer as untouched: it opened empty or a
// send just cleared it. Up and Down may walk the history from here.
func (a *App) resetComposer(key string) {
	h := a.history[key]
	if h == nil {
		h = &promptHistory{}
		a.history[key] = h
	}
	h.at, h.saved, h.shown, h.caret = -1, "", "", -1
	h.editing = false
}

// markEditing marks a session's composer as edited, as when it opens with a
// saved draft: the arrows must move inside that text, not replace it.
func (a *App) markEditing(key string) {
	h := a.history[key]
	if h == nil {
		h = &promptHistory{}
		a.history[key] = h
	}
	h.at, h.saved, h.shown, h.caret = -1, "", a.draft, -1
	h.editing = true
}

// recallPrompt moves through the session's prompts: step -1 is older, +1 is
// newer. It reports the text the composer should show. Down past the newest
// prompt brings back what was being typed before browsing started.
func (a *App) recallPrompt(key, current string, step int) (string, bool) {
	h := a.history[key]
	if h == nil {
		h = &promptHistory{at: -1}
		a.history[key] = h
	}
	items := a.promptList(key)
	if len(items) == 0 {
		return "", false
	}
	if h.at < 0 {
		if step > 0 {
			return "", false
		}
		h.saved = current
		h.at = len(items) - 1
		h.shown = items[h.at]
		h.caret = -1
		return h.shown, true
	}
	next := h.at + step
	if next < 0 {
		next = 0
	}
	if next >= len(items) {
		h.at = -1
		saved := h.saved
		h.saved, h.shown, h.caret = "", saved, -1
		// Returning to an empty draft leaves the input fresh again; returning
		// to a real draft leaves it edited.
		h.editing = strings.TrimSpace(saved) != ""
		return saved, true
	}
	h.at = next
	h.shown = items[h.at]
	h.caret = -1
	return h.shown, true
}

// endHistory leaves browsing mode, so the arrows go back to moving the caret.
// Moving the caret is itself an edit.
func (a *App) endHistory(key string) {
	if h := a.history[key]; h != nil {
		h.at, h.saved = -1, ""
		h.editing = true
	}
}

// settleHistory watches the composer without key events: typing is not
// reported to OnTextKey, and a click is no key event at all. A changed draft
// or a moved caret is the user taking over the input, so browsing ends and the
// composer stays in edit mode until it is fresh again.
func (a *App) settleHistory(key string, _, to int) {
	h := a.history[key]
	if h == nil {
		h = &promptHistory{at: -1}
		a.history[key] = h
	}
	typed := a.draft != h.shown
	if typed {
		h.editing = true
		h.shown = a.draft
	}
	caretMoved := h.caret >= 0 && to != h.caret
	if caretMoved {
		h.editing = true
	}
	if h.at >= 0 && (typed || caretMoved) {
		h.at, h.saved, h.caret = -1, "", to
		return
	}
	h.caret = to
}
