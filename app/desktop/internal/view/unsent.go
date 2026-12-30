package view

import (
	"os"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
)

// unsentTurn names one turn for the composer rollback: its session and the
// transcript's stable turn key.
func unsentTurn(sessionKey, turnKey string) string {
	return sessionKey + "\x00" + turnKey
}

// writerConflict reports whether an error block says another process held the
// conversation. The kind is authoritative; the text is what older transcripts
// carry, before events were classified when written.
func writerConflict(b *model.Block) bool {
	return b.ErrorKind == engine.ErrorKindBusy || engine.IsWriterConflict(b.Text)
}

// writerRefused reports whether t is a message the engine never started
// because another process held the session. Such a turn holds the prompt, the
// wait notices and a writer-conflict error, but no work of its own.
func writerRefused(t *model.Turn) bool {
	if t == nil || t.Status != "incomplete" {
		return false
	}
	user, refused := false, false
	for _, b := range t.Blocks {
		switch b.Kind {
		case model.BlockUser:
			user = true
		case model.BlockNotice, model.BlockWriterWait, model.BlockCompact, model.BlockWatch:
			// Notices explain the wait; they are not work.
		case model.BlockError:
			if !writerConflict(b) {
				return false
			}
			refused = true
		default:
			return false // A reply, thinking or tool call means the turn ran.
		}
	}
	return user && refused
}

// retractUnsent takes back a message this window sent that never started. The
// transcript keeps the turn for other clients, but this window shows no failed
// bubble: the text waits in the composer instead. A composer the user has
// typed into since is left alone, so nothing is overwritten.
func (a *App) retractUnsent(d *model.Detail) {
	if d == nil || len(d.Turns) == 0 {
		return
	}
	last := d.Turns[len(d.Turns)-1]
	turnKey := turnStableKey(last)
	if turnKey == "" {
		return
	}
	key := unsentTurn(d.Session.Key, turnKey)
	if a.unsentTurns[key] || !a.sentTurns[key] || !writerRefused(last) {
		return
	}
	var text string
	var images []string
	for _, b := range last.Blocks {
		if b.Kind == model.BlockUser {
			prompt := engine.Messages(d.Session.Engine).Decode(b.Text, false)
			text, images = prompt.Text, append(prompt.Images, prompt.Files...)
			if d.Session.Remote || !imagesExist(images) {
				// The files are gone, or they name the other machine's disk.
				// Keep the note so the paths are not lost.
				text, images = b.Text, nil
			}
			break
		}
	}
	text = strings.TrimSpace(text)
	if text == "" && len(images) == 0 {
		return
	}
	draft, attachments, quotes := a.drafts[d.Session.Key], a.attachmentDrafts[d.Session.Key], a.quoteDrafts[d.Session.Key]
	if a.selected == d.Session.Key {
		draft, attachments, quotes = a.draft, a.attachments, a.quotes
	}
	if strings.TrimSpace(draft) != "" || len(attachments) > 0 || len(quotes) > 0 {
		return
	}
	if a.unsentTurns == nil {
		a.unsentTurns = map[string]bool{}
	}
	a.unsentTurns[key] = true
	if a.selected == d.Session.Key {
		a.draft, a.attachments = text, images
		a.markEditing(d.Session.Key)
		a.sendErr = "消息未发送，已退回输入框"
		return
	}
	a.drafts[d.Session.Key] = text
	a.attachmentDrafts[d.Session.Key] = images
}

// imagesExist says whether every picture can be attached again from this
// machine: a remote session's paths name files on the other machine.
func imagesExist(paths []string) bool {
	for _, path := range paths {
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			return false
		}
	}
	return true
}
