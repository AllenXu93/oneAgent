//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/AllenXu93/oneAgent/daemonapi"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/turnresult"
)

// agyCopyParams runs on the machine that owns the source. Read the whole
// canonical conversation rather than the visible (possibly truncated) page.
func agyCopyParams(ctx context.Context, conversations *Conversations, key, at string, base session.RunParams) (session.RunParams, error) {
	id, ok := strings.CutPrefix(at, daemonapi.AgyCopyPrefix)
	if base.Engine != "agy" || !ok || id == "" || base.Resume != "" || base.Fork || base.ForkAt != "" {
		return session.RunParams{}, errors.New("Agy 分支需要有效的消息位置和独立的新会话")
	}
	t, err := conversations.Read(ctx, ConversationRead{ID: key, Raw: true})
	if err != nil {
		return session.RunParams{}, err
	}
	if t.HasEarlier {
		return session.RunParams{}, errors.New("无法取得完整的历史前缀，未创建分支")
	}
	events, err := agyBranchPrefix(t.Events, id)
	if err != nil {
		return session.RunParams{}, err
	}
	images, err := conversations.copyAgyImages(ctx, t.Session, events)
	if err != nil {
		return session.RunParams{}, err
	}
	base.Import = &session.ImportSpec{From: key, Events: events, AgyBranch: true, Images: images}
	return base, nil
}

func agyBranchPrefix(events []engine.Event, id string) ([]engine.Event, error) {
	cut := -1
	for i, e := range events {
		if e.MessageID == id {
			if cut >= 0 || engine.NormalizeType(e.Type) != engine.TypeAssistant {
				return nil, errors.New("所选位置不能唯一定位助手回复，请刷新会话")
			}
			cut = i
		}
	}
	if cut == -1 {
		return nil, errors.New("所选回复已变更或不存在，请刷新会话")
	}
	var kept []engine.Event
	var textBytes int
	for _, e := range events[:cut+1] {
		e.Type = engine.NormalizeType(e.Type)
		switch e.Type {
		case engine.TypeUser, engine.TypeAssistant, engine.TypeThinking, engine.TypeToolUse, engine.TypeToolResult, engine.TypeError, engine.TypeNotice:
		default:
			continue // usage accounting and in-flight deltas do not run again in the branch
		}
		if e.Type == engine.TypeUser {
			e.Text = engine.StripTaskContext(e.Text)
			e.Parts = userBranchParts(e.Parts)
			if e.Text == "" && len(e.Parts) == 0 {
				continue
			}
		}
		textBytes += len(e.Input)
		if len(e.Parts) > 0 {
			for _, part := range e.Parts {
				textBytes += len(part.Text)
			}
		} else {
			textBytes += len(e.Text) + len(e.Output)
		}
		if textBytes > session.MaxText {
			return nil, errors.New("分支的历史超过 1 MiB，无法完整复制")
		}
		kept = append(kept, e)
	}
	return kept, nil
}

// Strip the same leading runtime context from ordered parts as from Text. An
// image inside a stripped context block must not become a branch attachment.
func userBranchParts(parts []engine.MessagePart) []engine.MessagePart {
	if len(parts) == 0 {
		return nil
	}
	var joined strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			joined.WriteString(p.Text)
		} else {
			joined.WriteByte(0)
		}
	}
	raw := joined.String()
	clean := engine.StripTaskContext(raw)
	if raw == clean {
		return parts
	}
	if clean == "" {
		return nil
	}
	start := strings.LastIndex(raw, clean)
	end := start + len(clean)
	var out []engine.MessagePart
	pos := 0
	for _, part := range parts {
		n := 1
		if part.Type == "text" {
			n = len(part.Text)
		}
		if pos+n > start && pos < end {
			if part.Type == "text" {
				part.Text = part.Text[max(0, start-pos):min(n, end-pos)]
			}
			out = append(out, part)
		}
		pos += n
	}
	return out
}

// copyAgyImages freezes each recorded occurrence to the same bytes under the
// local content-addressed cache. The new journal can materialize its own assets
// from these paths even if the original workspace files change or disappear.
func (s *Conversations) copyAgyImages(ctx context.Context, key string, events []engine.Event) ([]string, error) {
	var images []string
	var imageBytes int
	for i := range events {
		e := &events[i]
		if len(e.Parts) == 0 {
			e.Parts, _ = engine.MessageParts(e.MediaText())
		}
		if len(e.Parts) == 0 {
			continue
		}
		var text strings.Builder
		for _, part := range e.Parts {
			switch part.Type {
			case "text":
				text.WriteString(part.Text)
			case "image":
				if part.Status == "missing" {
					text.WriteString("[图片无法读取]")
					continue
				}
				_, asset, data, err := s.db.ResultAsset(ctx, key, part.AttachmentID, true)
				if err != nil {
					return nil, fmt.Errorf("无法复制原会话的图片: %w", err)
				}
				mime, err := turnresult.ImageType(data)
				if err != nil || asset.Status != "ready" || mime != asset.MIME || turnresult.Digest(data) != asset.Version {
					return nil, errors.New("原会话保存的图片不完整，未创建分支")
				}
				imageBytes += len(data)
				if imageBytes > turnresult.MaxImages*turnresult.MaxImage {
					return nil, errors.New("分支图片合计超过 64 MiB，无法完整复制")
				}
				path, err := engine.SaveImage(data, mime)
				if err != nil {
					return nil, fmt.Errorf("无法保存分支图片: %w", err)
				}
				images = append(images, path)
				fmt.Fprintf(&text, "![图片](<%s>)", (&url.URL{Path: path}).EscapedPath())
			default:
				return nil, fmt.Errorf("无法复制消息内容类型 %q", part.Type)
			}
		}
		if e.Type == engine.TypeToolResult {
			e.Output = text.String()
		} else {
			e.Text = text.String()
		}
	}
	return images, nil
}
