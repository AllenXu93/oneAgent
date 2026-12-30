package pi

import (
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/engine/driver/message"
)

func Messages() message.Codec {
	c := message.Mentions("pi", "session")
	c.DecodeFiles = decode
	return c
}

// A Pi transcript can contain an expanded file and its image block. Sending
// the reference again lets the CLI read the current file, never a stale dump.
func decode(text string, hasImages bool) (string, []string) {
	rest := strings.TrimSpace(text)
	if strings.HasPrefix(rest, `<file name="`) {
		var files []string
		for strings.HasPrefix(rest, `<file name="`) {
			path, content, ok := strings.Cut(rest[len(`<file name="`):], `">`)
			if !ok || !filepath.IsAbs(path) || strings.ContainsAny(path, "\r\n") {
				return text, nil
			}
			_, tail, ok := strings.Cut(content, "</file>")
			if !ok || tail != "" && !strings.HasPrefix(tail, "\n") && !strings.HasPrefix(tail, "\r\n") {
				return text, nil
			}
			rest = strings.TrimSpace(tail)
			if !message.IsImage(path) || !hasImages && !strings.Contains(text, "![图片](") {
				files = append(files, path)
			}
		}
		return rest, files
	}
	return message.DecodeMentions(text, hasImages)
}
