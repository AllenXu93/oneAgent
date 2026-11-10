//go:build darwin || linux

package daemon

import (
	"context"
	"os"
	"strings"

	"github.com/AllenXu93/oneAgent/collect"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

type mediaSnapshot struct {
	tip  int64
	text map[[2]int64]string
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
		cached = mediaSnapshot{tip: tip, text: s.readNativeMedia(ctx, key)}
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

func (s *Conversations) readNativeMedia(ctx context.Context, key local.Key) map[[2]int64]string {
	progress, err := s.db.Progress(ctx)
	if err != nil {
		return nil
	}
	p, ok := progress[key]
	if !ok || p.Excluded || p.Path == "" {
		return nil
	}
	info, err := os.Stat(p.Path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	src := collect.Source{Engine: key.Engine, NativeID: key.NativeID, Path: p.Path, Compressed: strings.HasSuffix(p.Path, ".zst")}
	if p.Meta.Subagent {
		src.Parent = "subagent"
	}
	meta := collect.Meta{}
	text := map[[2]int64]string{}
	for offset := int64(0); ; {
		if ctx.Err() != nil {
			return nil
		}
		records, next, err := collect.Read(src, offset, batchLines, &meta)
		if err != nil {
			return nil
		}
		for _, r := range records {
			if r.Event.Type == engine.TypeUser && hasMessageImages(r.Event.Text) {
				text[[2]int64{r.Offset, int64(r.Index)}] = r.Event.Text
			}
		}
		if next == offset || next >= p.Offset {
			return text
		}
		offset = next
	}
}
