// Package message defines a driver's bidirectional prompt and session URI
// conventions. It is independent of the transport, storage and view layers.
package message

import (
	"path/filepath"
	"strconv"
	"strings"
)

// Prompt contains logical references. Images travel separately in Request.Images
// so Encode never inlines a disk path in place of an image content block.
type Prompt struct {
	Text          string
	Files, Images []string
	// Keep an imported reply lossless without treating edited text as a reply.
	nativeReply string
}

type Codec struct {
	// TitleText optionally recognizes older headers too ambiguous to strip
	// from the displayed message. The original event remains untouched.
	TitleText           func(string) string
	DecodeReply         func(string) (string, bool)
	Scheme, SessionHost string
	Aliases             []string
	DecodeFiles         func(text string, hasImages bool) (string, []string)
	EncodeFiles         func(text string, files []string) string
}

// Mentions is the common CLI convention. A driver can override either direction.
func Mentions(scheme, host string) Codec {
	return Codec{Scheme: scheme, SessionHost: host, DecodeFiles: DecodeMentions, EncodeFiles: EncodeMentions}
}

func (c Codec) Encode(p Prompt) string {
	if len(p.Files) > 0 {
		return c.EncodeFiles(p.Text, p.Files)
	}
	if p.Text == "" && len(p.Images) > 0 {
		return "请查看附件中的图片。"
	}
	if p.nativeReply != "" && c.DecodeReply != nil && len(p.Images) == 0 {
		if body, ok := c.DecodeReply(p.nativeReply); ok && body == p.Text {
			return p.nativeReply
		}
	}
	return p.Text
}

func (c Codec) Decode(text string, hasImages bool) Prompt {
	if c.DecodeReply != nil {
		if body, ok := c.DecodeReply(text); ok {
			return Prompt{Text: body, nativeReply: text}
		}
	}
	body, images := SplitImages(text)
	var files []string
	if strings.Contains(body, "附件文件：") {
		body, files = splitPathNote(body, "附件文件：")
	}
	if len(files) == 0 {
		body, files = c.DecodeFiles(body, hasImages || len(images) > 0)
	}
	return Prompt{Text: body, Files: files, Images: images}
}

func EncodeMentions(text string, files []string) string {
	var refs []string
	for _, path := range files {
		if strings.ContainsAny(path, " \t\n\r\"\\") {
			path = strconv.Quote(path)
		}
		refs = append(refs, "@"+path)
	}
	if text != "" {
		text += "\n\n"
	}
	return text + strings.Join(refs, "\n")
}

func DecodeMentions(text string, _ bool) (string, []string) {
	rest := strings.TrimSpace(text)
	// Standalone absolute @mentions. Only a trailing attachment paragraph
	// qualifies. Inline references remain part of the user's words.
	if !strings.Contains(rest, "@") {
		return text, nil
	}
	start := 0
	if at := strings.LastIndex(rest, "\n\n"); at >= 0 {
		start = at + 2
	}
	var paths []string
	for _, line := range strings.Split(rest[start:], "\n") {
		path, ok := strings.CutPrefix(strings.TrimSpace(line), "@")
		if !ok {
			return text, nil
		}
		if strings.HasPrefix(path, `"`) {
			unquoted, err := strconv.Unquote(path)
			if err != nil {
				return text, nil
			}
			path = unquoted
		} else if strings.ContainsAny(path, " \t") {
			return text, nil
		}
		if !filepath.IsAbs(path) {
			return text, nil
		}
		paths = append(paths, path)
	}
	return strings.TrimSpace(rest[:start]), paths
}

// ImageNote is the stable transcript representation. A driver sends the
// images through its own transport independently of this representation.
const ImageNote = "Local image files, to read with the Read tool:"
const DegradedImageNote = "Local image files:"

func WithImages(text string, paths []string, header string) string {
	if len(paths) == 0 {
		return text
	}
	return text + "\n\n" + header + "\n- " + strings.Join(paths, "\n- ")
}

// SplitImages accepts only an entire trailing list of paths. Partial notes
// and examples inside a fenced block must remain visible.
func SplitImages(text string) (string, []string) {
	if !strings.Contains(text, "Local image files") {
		return text, nil
	}
	if body, paths := splitPathNote(text, ImageNote); len(paths) > 0 {
		return body, paths
	}
	return splitPathNote(text, DegradedImageNote)
}

func splitPathNote(text, header string) (string, []string) {
	i := strings.LastIndex(text, "\n\n"+header+"\n")
	start := i + 2
	if i < 0 {
		if !strings.HasPrefix(text, header+"\n") {
			return text, nil
		}
		start, i = 0, 0
	}
	var paths []string
	for _, line := range strings.Split(strings.TrimRight(text[start+len(header)+1:], "\n"), "\n") {
		if !strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "* ") {
			return text, nil
		}
		path := strings.TrimSpace(line[2:])
		if !filepath.IsAbs(path) {
			return text, nil
		}
		paths = append(paths, path)
	}
	return text[:i], paths
}

// imageExts are the attachments an engine can take as images. Everything else
// travels as a path in the prompt, which every engine can read.
var imageExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".webp": true, ".bmp": true, ".heic": true, ".tif": true, ".tiff": true,
}

func IsImage(path string) bool {
	return imageExts[strings.ToLower(filepath.Ext(path))]
}
