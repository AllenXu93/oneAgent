//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store/local"
)

// copyHistoryParams freezes the selected canonical prefix on the source machine.
func copyHistoryParams(ctx context.Context, conversations *Conversations, key, id string, base session.RunParams) (session.RunParams, error) {
	_, t, err := conversations.snapshot(ctx, key, true)
	if err != nil {
		return session.RunParams{}, err
	}
	events, err := readBranchPrefix(ctx, conversations.db, t.Session, id)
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

func readBranchPrefix(ctx context.Context, db *local.Store, key, id string) ([]engine.Event, error) {
	var prefix branchPrefix
	err := db.VisitPrefixThrough(ctx, key, id, func(e engine.Event) error {
		if e.MessageID == id && engine.NormalizeType(e.Type) != engine.TypeAssistant {
			return errors.New("所选消息不是助手回复")
		}
		return prefix.add(e)
	})

	if err != nil {
		return nil, err
	}
	return prefix.events, nil
}

type branchPrefix struct {
	events    []engine.Event
	textBytes int
}

func (p *branchPrefix) add(e engine.Event) error {
	e.Type = engine.NormalizeType(e.Type)
	switch e.Type {
	case engine.TypeUser, engine.TypeAssistant, engine.TypeThinking, engine.TypeToolUse, engine.TypeToolResult, engine.TypeError, engine.TypeNotice:
	default:
		return nil // usage accounting and in-flight deltas do not run again in the branch
	}
	if e.Type == engine.TypeUser {
		e.Text = engine.StripTaskContext(e.Text)
		e.Parts = userBranchParts(e.Parts)
		if e.Text == "" && len(e.Parts) == 0 {
			return nil
		}
	}
	p.textBytes += len(e.Input)
	if len(e.Parts) > 0 {
		for _, part := range e.Parts {
			p.textBytes += len(part.Text)
		}
	} else {
		p.textBytes += len(e.Text) + len(e.Output)
	}
	if p.textBytes > session.MaxText {
		return errors.New("分支的历史超过 1 MiB，无法完整复制")
	}
	p.events = append(p.events, e)
	return nil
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
