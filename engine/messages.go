package engine

import (
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/engine/driver/message"
)

// MessageDriver is optional so external drivers can keep the path convention.
type MessageDriver interface{ MessageCodec() message.Codec }

func Messages(id string) message.Codec {
	d, _ := Lookup(id)
	if driver, ok := d.(MessageDriver); ok {
		return driver.MessageCodec()
	}
	return message.Mentions("oneagent", "session")
}

func EncodePrompt(id, text string, images, files []string) string {
	return Messages(id).Encode(message.Prompt{Text: text, Images: images, Files: files})
}

func PromptTitle(id, text string) string {
	codec := Messages(id)
	if codec.TitleText != nil {
		if title := codec.TitleText(text); title != text {
			return Title(title)
		}
	}
	p := codec.Decode(text, false)
	if p.Text == "" && len(p.Files) > 0 {
		return Title(filepath.Base(p.Files[0]))
	}
	return Title(p.Text)
}

// DecodePrompt keeps the transport's ordered image slots and the original
// transcript intact, even when only the public parts survived remote hydration.
func DecodePrompt(id, text string, original []MessagePart, attached []string) (body string, images, files []string, parts []MessagePart) {
	codec := Messages(id)
	hasImages := slices.ContainsFunc(original, func(p MessagePart) bool { return p.Type == "image" })
	prompt := codec.Decode(text, hasImages)
	body, images, files, parts = prompt.Text, prompt.Images, prompt.Files, original
	add := func(paths []string) {
		for _, path := range paths {
			if !slices.Contains(files, path) {
				files = append(files, path)
			}
		}
	}
	add(attached)
	if len(parts) == 0 {
		return
	}
	var joined strings.Builder
	copied := false
	for i, part := range parts {
		if part.Type != "text" {
			continue
		}
		p := codec.Decode(part.Text, hasImages)
		add(p.Files)
		if p.Text != part.Text {
			if !copied {
				parts = slices.Clone(parts)
				copied = true
			}
			parts[i].Text = p.Text
		}
		joined.WriteString(p.Text)
	}
	body = strings.TrimSpace(joined.String())
	return
}

// PromptDisplay is an optional companion to the original user event for
// clients without a native driver. It never supplies an image download path.
type PromptDisplay struct {
	Watch *Watch        `json:"watch,omitempty"`
	Text  string        `json:"text"`
	Parts []MessagePart `json:"parts,omitempty"`
	Files []string      `json:"files,omitempty"`
}

func DisplayPrompt(id, text string, parts []MessagePart) *PromptDisplay {
	if w, ok := WatchNotice(StripTaskContext(text)); ok {
		return &PromptDisplay{Text: text, Watch: w}
	}
	body, images, files, decoded := DecodePrompt(id, text, parts, nil)
	if len(images) > 0 && !slices.ContainsFunc(parts, func(p MessagePart) bool { return p.Type == "image" }) {
		return nil // legacy image references have no authorized slot
	}
	if len(files) == 0 && slices.Equal(parts, decoded) && (body == text || len(parts) > 0) {
		return nil
	}
	return &PromptDisplay{Text: body, Parts: decoded, Files: files}
}

type SessionLink = message.SessionLink

func ParseSessionLink(raw string) (SessionLink, bool) {
	if !strings.Contains(raw, "://") {
		return SessionLink{}, false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return SessionLink{}, false
	}
	if u.Scheme == "oneagent" {
		return message.Mentions("oneagent", "session").ParseLink(u)
	}
	if d, _ := Lookup(u.Scheme); d != nil {
		if m, ok := d.(MessageDriver); ok {
			return m.MessageCodec().ParseLink(u)
		}
	}
	for _, d := range All() {
		if m, ok := d.(MessageDriver); ok && slices.Contains(m.MessageCodec().Aliases, u.Scheme) {
			return m.MessageCodec().ParseLink(u)
		}
	}
	return SessionLink{}, false
}

var sessionURI = regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.-]*://[A-Za-z0-9_.~:/%?&=+#-]+`)

// SessionLinkRanges returns byte offsets in plain text. Markdown callers omit
// code fences and existing links before passing a run here.
func SessionLinkRanges(text string) [][2]int {
	var ranges [][2]int
	for _, match := range sessionURI.FindAllStringIndex(text, -1) {
		raw := strings.TrimRight(text[match[0]:match[1]], ".")
		if _, ok := ParseSessionLink(raw); ok {
			ranges = append(ranges, [2]int{match[0], match[0] + len(raw)})
		}
	}
	return ranges
}
