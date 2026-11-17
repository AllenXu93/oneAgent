//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"os"
	"strings"

	"github.com/AllenXu93/oneAgent/collect"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

type mediaSnapshot struct {
	tip int64
	// scanned is how far into the native file text holds media for. A growing
	// session extends the map instead of scanning the whole file again.
	scanned int64
	text    map[[2]int64]string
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
		cached.tip = tip
		cached = s.readNativeMedia(ctx, key, cached, ok)
		s.media[key] = cached
	}
	for i := range events {
		e := &events[i]
		if hasMessageImages(e.Event.Text) {
			continue
		}
		text := cached.text[[2]int64{e.Offset, int64(e.Index)}]
		if text != "" && messageMatchText(text) == messageMatchText(e.Event.Text) {
			e.Event.Text = text
		}
	}
}

// mediaLine keeps the media scan to lines that can hold an image: every image
// block a driver reads names one, and a Markdown image in text starts with "![".
// Parsing the rest of a long session file again is what made a first read slow.
func mediaLine(line []byte) bool {
	return bytes.Contains(line, []byte("image")) || bytes.Contains(line, []byte("!["))
}

// readNativeMedia scans the native file up to the collected offset for user
// messages that still carry images. When the file only grew since the last
// scan, it continues from there and keeps the earlier map: a long session is
// polled while it runs, and rescanning it from the start on every new event is
// what made reading a live session slow.
func (s *Conversations) readNativeMedia(ctx context.Context, key local.Key, prev mediaSnapshot, have bool) mediaSnapshot {
	empty := mediaSnapshot{}
	progress, err := s.db.Progress(ctx)
	if err != nil {
		return empty
	}
	p, ok := progress[key]
	if !ok || p.Excluded || p.Path == "" {
		return empty
	}
	info, err := os.Stat(p.Path)
	if err != nil || !info.Mode().IsRegular() {
		return empty
	}
	start := int64(0)
	text := map[[2]int64]string{}
	// An append-only file keeps the offsets already scanned valid. A rewritten
	// or truncated one starts over.
	if have && prev.scanned > 0 && prev.scanned <= p.Offset && info.Size() >= prev.scanned {
		start, text = prev.scanned, prev.text
		if text == nil {
			text = map[[2]int64]string{}
		}
	}
	src := collect.Source{Engine: key.Engine, NativeID: key.NativeID, Path: p.Path, Compressed: strings.HasSuffix(p.Path, ".zst")}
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
			if r.Event.Type == engine.TypeUser && hasMessageImages(r.Event.Text) {
				text[[2]int64{r.Offset, int64(r.Index)}] = r.Event.Text
			}
		}
		if next == offset || next >= p.Offset {
			return mediaSnapshot{scanned: p.Offset, text: text}
		}
		offset = next
	}
}
