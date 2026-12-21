package engine

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// MessagePart is one ordered text or image block in an event. AttachmentID
// names an occurrence, even when multiple blocks refer to identical bytes.
type MessagePart struct {
	Type         string `json:"type"`
	Text         string `json:"text,omitempty"`
	AttachmentID string `json:"attachment_id,omitempty"`
	Status       string `json:"status,omitempty"`
}

// MessageImage retains the source alongside an ordered part only on the
// collecting machine. It is never sent as an attachment download target.
type MessageImage struct {
	Part   int
	Source string
	Alt    string
}

var imageParts = regexp.MustCompile(`!\[([^\]\n]*)\]\((?:<([^>\n]+)>|([^\)\n]+))\)|\[(图片无法读取|图片未提供可读取的地址)\]`)

// MessageParts preserves the positions of pictures already represented by the
// native drivers as Markdown, including explicit unreadable placeholders.
func MessageParts(text string) ([]MessagePart, []MessageImage) {
	const note = "\n\nLocal image files, to read with the Read tool:\n"
	if at := strings.LastIndex(text, note); at >= 0 && !imageCode(text, at) {
		var imageLines []string
		for _, line := range strings.Split(strings.TrimRight(text[at+len(note):], "\n"), "\n") {
			path, ok := strings.CutPrefix(line, "- ")
			if !ok || !filepath.IsAbs(path) {
				imageLines = nil
				break
			}
			imageLines = append(imageLines, imageMarkdown(path))
		}
		if len(imageLines) > 0 {
			text = text[:at] + "\n\n" + strings.Join(imageLines, "\n\n")
		}
	}
	matches := imageParts.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return nil, nil
	}
	parts := make([]MessagePart, 0, len(matches)*2+1)
	images := make([]MessageImage, 0, len(matches))
	start := 0
	for _, m := range matches {
		if imageCode(text, m[0]) || m[0] > 0 && text[m[0]-1] == 92 {
			continue
		}
		if m[0] > start {
			parts = append(parts, MessagePart{Type: "text", Text: text[start:m[0]]})
		}
		alt := ""
		if m[2] >= 0 {
			alt = text[m[2]:m[3]]
		}
		source := ""
		switch {
		case m[4] >= 0:
			source = text[m[4]:m[5]]
		case m[6] >= 0:
			source = text[m[6]:m[7]]
		}
		images = append(images, MessageImage{Part: len(parts), Source: source, Alt: alt})
		parts = append(parts, MessagePart{Type: "image", Status: "missing"})
		start = m[1]
	}
	if len(images) == 0 {
		return nil, nil
	}
	if start < len(text) {
		parts = append(parts, MessagePart{Type: "text", Text: text[start:]})
	}
	return parts, images
}

// imageCode skips Markdown fenced and inline code, whose image syntax is literal.
func imageCode(text string, at int) bool {
	var fence byte
	var fenceLen, inline int
	for offset := 0; offset <= at; {
		end := strings.IndexByte(text[offset:], 10)
		if end < 0 {
			end = len(text)
		} else {
			end += offset
		}
		line := text[offset:end]
		trim := strings.TrimLeft(line, " ")
		indent := len(line) - len(trim)
		if indent <= 3 && len(trim) > 0 && (trim[0] == 96 || trim[0] == 126) {
			n := 0
			for n < len(trim) && trim[n] == trim[0] {
				n++
			}
			if n >= 3 {
				if offset+indent <= at && at <= end {
					return true
				}
				if fence == 0 {
					fence, fenceLen, inline = trim[0], n, 0
				} else if trim[0] == fence && n >= fenceLen && strings.TrimSpace(trim[n:]) == "" {
					fence, fenceLen = 0, 0
				}
				offset = end + 1
				continue
			}
		}
		if fence == 0 {
			limit := min(at, end)
			for i := offset; i < limit; {
				if text[i] != 96 {
					i++
					continue
				}
				start := i
				for i < limit && text[i] == 96 {
					i++
				}
				if inline == i-start {
					inline = 0
				} else if inline == 0 {
					inline = i - start
				}
			}
		}
		if end >= at {
			break
		}
		offset = end + 1
	}
	return fence != 0 || inline != 0
}

func (e Event) MediaText() string {
	if e.Type == TypeToolResult {
		return e.Output
	}
	switch e.Type {
	case TypeUser, TypeAssistant:
		return e.Text
	}
	return ""
}

// CachedImageDir is the private directory used by SaveImage on this machine.
func CachedImageDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "oneagent", "attachments"), nil
}
