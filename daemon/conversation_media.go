//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"os"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/collect"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

type mediaSnapshot struct {
	tip        int64
	generation int64
	// scanned is how far into the native file text holds media for. A growing
	// session extends the map instead of scanning the whole file again.
	scanned  int64
	text     map[[2]int64]string
	queueIDs map[int64]string
	// savedAt is when this scan was last written to the store, so a live
	// session does not write its map on every new line.
	savedAt time.Time
}

// recoverMedia enriches old collected rows at their original source position.
// The archived transcript still comes from SQLite, including its boundaries.
func (s *Conversations) recoverMedia(ctx context.Context, ref store.Ref, tip int64, events []store.Event) {
	if len(events) == 0 {
		return
	}
	key := local.Key{Engine: ref.Engine, NativeID: ref.NativeID}
	cached, ok := s.media[key]
	if !ok || cached.tip != tip {
		cached = s.readNativeMedia(ctx, key, cached, ok)
		cached.tip = tip
		s.media[key] = cached
	}
	for i := range events {
		e := &events[i]
		if hasMessageImages(e.Event.MediaText()) {
			continue
		}
		text := cached.text[[2]int64{e.Offset, int64(e.Index)}]
		if text != "" && messageMatchText(text) == messageMatchText(e.Event.MediaText()) {
			if e.Event.Type == engine.TypeToolResult {
				e.Event.Output = text
			} else {
				e.Event.Text = text
			}
		}
	}
}

// mediaLine keeps the media scan to lines that can hold an image: every image
// block a driver reads names one, and a Markdown image in text starts with "![".
// Parsing the rest of a long session file again is what made a first read slow.
func mediaLine(line []byte) bool {
	return bytes.Contains(line, []byte("image")) || bytes.Contains(line, []byte("!["))
}

// readNativeMedia scans the native file up to the collected offset for
// events that still carry images. When the file only grew since the last
// scan, it continues from there and keeps the earlier map: a long session is
// polled while it runs, and rescanning it from the start on every new event is
// what made reading a live session slow.
func (s *Conversations) readNativeMedia(ctx context.Context, key local.Key, prev mediaSnapshot, have bool) mediaSnapshot {
	empty := mediaSnapshot{}
	p, ok, err := s.db.ProgressOf(ctx, key)
	if err != nil || !ok || p.Excluded || p.Path == "" {
		return empty
	}
	if have && prev.generation != p.Generation {
		have = false
	}
	if p.Missing && have {
		return prev
	}
	info, err := os.Stat(p.Path)
	if err != nil || !info.Mode().IsRegular() {
		return empty
	}
	start := int64(0)
	text := map[[2]int64]string{}
	var savedAt time.Time
	var queueIDs map[int64]string
	ref := key.Engine + ":" + key.NativeID
	compressed := strings.HasSuffix(p.Path, ".zst")
	// An append-only file keeps the offsets already scanned valid. A rewritten
	// or truncated one starts over.
	if have && prev.scanned > 0 && prev.scanned <= p.Offset && (compressed || info.Size() >= prev.scanned) {
		start, text, savedAt = prev.scanned, prev.text, prev.savedAt
		queueIDs = prev.queueIDs
		if text == nil {
			text = map[[2]int64]string{}
		}
	} else if scanned, saved, found, err := s.db.LoadConversationMedia(ctx, ref); err == nil && found &&
		scanned <= p.Offset && (compressed || info.Size() >= scanned) {
		start, text, savedAt = scanned, saved, time.Now()
		if text == nil {
			text = map[[2]int64]string{}
		}
	}
	src := collect.Source{Engine: key.Engine, NativeID: key.NativeID, Path: p.Path, Compressed: compressed}
	if p.Meta.Subagent {
		src.Parent = "subagent"
	}
	meta := collect.Meta{}
	for offset := start; ; {
		if ctx.Err() != nil {
			return empty
		}
		records, next, err := collect.ReadMatching(src, offset, batchLines, &meta, mediaLine)
		if err != nil {
			return empty
		}
		for _, r := range records {
			if media := r.Event.MediaText(); hasMessageImages(media) {
				text[[2]int64{r.Offset, int64(r.Index)}] = media
			}
		}
		if next == offset || next >= p.Offset {
			snap := mediaSnapshot{generation: p.Generation, scanned: p.Offset, text: text, queueIDs: queueIDs, savedAt: savedAt}
			if savedAt.IsZero() || time.Since(savedAt) > 30*time.Second {
				if err := s.db.SaveConversationMediaAtGeneration(ctx, key, p.Generation, p.Offset, text); err == nil {
					snap.savedAt = time.Now()
				}
			}
			return snap
		}
		offset = next
	}
}
