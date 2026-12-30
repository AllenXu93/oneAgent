package view

import (
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
)

var codexLines = regexp.MustCompile(` \(lines? ([0-9]+)(?:[-–][0-9]+)?\)$`)

// Only unwrap complete envelopes. Pasted examples, incomplete streams and
// unknown headers remain readable, including anything after the request.
func splitFileAttachments(text string) (string, []string) {
	if strings.Contains(text, "附件文件：") {
		if body, paths := splitPathNote(text, "附件文件："); len(paths) != 0 {
			return body, paths
		}
	}
	rest := strings.TrimSpace(text)
	if strings.HasPrefix(rest, "# Files mentioned by the user:") {
		var paths []string
		_, rest, _ = strings.Cut(rest, "\n")
		for rest != "" {
			line, tail, _ := strings.Cut(rest, "\n")
			rest = tail
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			for _, marker := range []string{"## My request:", "## My request for Codex:"} {
				if body, ok := strings.CutPrefix(line, marker); ok && len(paths) > 0 {
					return strings.TrimSpace(body + "\n" + rest), paths
				}
			}
			if !strings.HasPrefix(line, "## ") {
				return text, nil
			}
			_, path, ok := strings.Cut(line, ": ")
			if !ok || !filepath.IsAbs(path) {
				return text, nil
			}
			paths = append(paths, codexLines.ReplaceAllString(path, "#L$1"))
		}
		return text, nil
	}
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
			if !isImagePath(path) || !strings.Contains(text, "![图片](") {
				files = append(files, path)
			}
		}
		return rest, files
	}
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

// Parts may be the only remaining copy of the text after remote hydration.
// Keep each image occurrence in place and leave the stored block untouched.
func promptAttachments(b *model.Block) (body string, images, files []string, parts []engine.MessagePart) {
	body, images = splitImageFiles(b.Text)
	body, files = splitFileAttachments(body)
	parts = b.Parts
	add := func(paths []string) {
		for _, path := range paths {
			if !slices.Contains(files, path) {
				files = append(files, path)
			}
		}
	}
	add(b.Files)
	if len(parts) == 0 {
		return
	}
	var joined strings.Builder
	copied := false
	for i, part := range parts {
		if part.Type != "text" {
			continue
		}
		clean, paths := splitFileAttachments(part.Text)
		if strings.HasPrefix(strings.TrimSpace(part.Text), `<file name="`) && len(parts) > 1 {
			paths = slices.DeleteFunc(paths, isImagePath)
		}
		add(paths)
		if clean != part.Text {
			if !copied {
				parts = slices.Clone(parts)
				copied = true
			}
			parts[i].Text = clean
		}
		joined.WriteString(clean)
	}
	body = strings.TrimSpace(joined.String())
	return
}
