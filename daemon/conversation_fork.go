//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"os"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/collect"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

type forkPointSnapshot struct {
	tip, generation, scanned int64
	meta                     engine.SessionMeta
	points                   map[[2]int64]forkPointMessage
}

type forkPointMessage struct{ id, text string }

// recoverForkPoints follows media recovery: enrich the opened conversation at
// its original offsets after observation identities have been calculated. Old
// collected rows and their stable message identities are never rewritten.
func (s *Conversations) recoverForkPoints(ctx context.Context, ref store.Ref, tip int64, events []store.Event) bool {
	if ref.Engine != "codex" {
		return true
	}
	missing := false
	for _, e := range events {
		if e.Event.Type == engine.TypeAssistant && e.Event.NativeMessageID == "" {
			missing = true
			break
		}
	}
	if !missing {
		return true
	}
	key := local.Key{Engine: ref.Engine, NativeID: ref.NativeID}
	cached, have := s.forkPoints[key]
	ready := true
	if !have || cached.tip != tip {
		var next forkPointSnapshot
		next, ready = s.readNativeForkPoints(ctx, key, cached, have)
		if ready {
			cached = next
			cached.tip = tip
			if s.forkPoints == nil {
				s.forkPoints = map[local.Key]forkPointSnapshot{}
			}
			s.forkPoints[key] = cached
		}
	}
	if !ready {
		// Keep the last valid snapshot for a later retry, but do not attach
		// its offsets to a newer collection checkpoint that we could not verify.
		return false
	}
	for i := range events {
		e := &events[i]
		if e.Event.Type == engine.TypeAssistant && e.Event.NativeMessageID == "" {
			point := cached.points[[2]int64{e.Offset, int64(e.Index)}]
			if point.id != "" && messageMatchText(point.text) == messageMatchText(e.Event.Text) {
				e.Event.NativeMessageID = point.id
			}
		}
	}
	return ready
}

func forkPointLine(line []byte) bool {
	return bytes.Contains(line, []byte(`"turn_context"`)) ||
		bytes.Contains(line, []byte(`"task_started"`)) ||
		bytes.Contains(line, []byte(`"assistant"`))
}

func (s *Conversations) readNativeForkPoints(ctx context.Context, key local.Key, prev forkPointSnapshot, have bool) (forkPointSnapshot, bool) {
	if ctx.Err() != nil {
		return prev, false
	}
	p, ok, err := s.db.ProgressOf(ctx, key)
	if err != nil || !ok || p.Excluded || p.Path == "" {
		return prev, false
	}
	if have && prev.generation != p.Generation {
		have = false
	}
	if p.Missing && have {
		return prev, prev.scanned >= p.Offset
	}
	info, err := os.Stat(p.Path)
	if err != nil || !info.Mode().IsRegular() {
		return prev, false
	}
	compressed := strings.HasSuffix(p.Path, ".zst")
	src := collect.Source{Engine: key.Engine, NativeID: key.NativeID, Path: p.Path, Compressed: compressed}
	stamp := decodeNativeStamp(p.Stamp)
	// Offsets and matching reply text do not establish transcript identity. A
	// replacement can have the same size and words with entirely different turns.
	// Wait for collection to establish a checkpoint when upgrading a legacy DB.
	if len(stamp.Digest) == 0 {
		return prev, false
	}
	continues, err := nativeContinues(src, info, nativeFileIdentity(info), p, stamp)
	if err != nil || !continues {
		return prev, false
	}
	if !have || prev.scanned > p.Offset || (!compressed && info.Size() < prev.scanned) {
		prev = forkPointSnapshot{points: map[[2]int64]forkPointMessage{}}
	}
	if prev.points == nil {
		prev.points = map[[2]int64]forkPointMessage{}
	} else {
		points := make(map[[2]int64]forkPointMessage, len(prev.points))
		for position, point := range prev.points {
			points[position] = point
		}
		prev.points = points
	}
	prev.generation = p.Generation
	for offset := prev.scanned; offset < p.Offset; {
		if ctx.Err() != nil {
			return prev, false
		}
		records, next, err := collect.ReadMatching(src, offset, batchLines, &prev.meta, forkPointLine)
		if err != nil {
			return prev, false
		}
		for _, r := range records {
			if r.Event.Type == engine.TypeAssistant && r.Event.NativeMessageID != "" {
				prev.points[[2]int64{r.Offset, int64(r.Index)}] = forkPointMessage{id: r.Event.NativeMessageID, text: r.Event.Text}
			}
		}
		prev.scanned = next
		if next == offset {
			break
		}
		offset = next
	}
	if ctx.Err() != nil || checkNativePath(src, info) != nil {
		return prev, false
	}
	after, err := os.Stat(p.Path)
	if err != nil {
		return prev, false
	}
	continues, err = nativeContinues(src, after, nativeFileIdentity(after), p, stamp)
	if err != nil || !continues {
		return prev, false
	}
	return prev, prev.scanned >= p.Offset
}
