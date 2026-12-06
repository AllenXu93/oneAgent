//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/store"
)

const (
	sessionFileTextLimit  = 256 << 10
	sessionFileImageLimit = 8 << 20
)

// sessionFileResult is one file a remote client can preview. Text is returned
// as a string; a supported image is returned as base64 bytes with its MIME
// type, so the phone needs no second request.
type sessionFileResult struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	Content   string `json:"content,omitempty"`
	Data      string `json:"data,omitempty"`
	MIME      string `json:"mime,omitempty"`
	Size      int64  `json:"size"`
	Truncated bool   `json:"truncated,omitempty"`
}

// readSessionFile answers a read_file command. The session row is the source
// of the directory boundary: a client cannot choose it.
func (d *daemon) readSessionFile(ctx context.Context, command store.Command) (any, error) {
	if command.Engine == "" || command.NativeID == "" {
		return nil, errors.New("读取文件需要会话")
	}
	row, err := d.db.GetSession(ctx, store.Ref{Engine: command.Engine, NativeID: command.NativeID})
	if err != nil {
		return nil, errors.New("找不到这个会话")
	}
	if row.CWD == "" || row.Owner != "" {
		return nil, errors.New("这个会话没有可供读取的工作目录")
	}
	path, err := resolveSessionFile(row.CWD, command.Path)
	if err != nil {
		return nil, err
	}
	return readSessionFileContent(path)
}

// resolveSessionFile turns a requested path into a real path under cwd. Both
// the directory and the file are resolved through symlinks, so neither ".."
// nor a link can leave the session's working directory.
func resolveSessionFile(cwd, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return "", errors.New("缺少文件路径")
	}
	if strings.ContainsRune(requested, 0) {
		return "", errors.New("文件路径无效")
	}
	if strings.HasPrefix(requested, "~/") {
		return "", errors.New("只能读取会话工作目录内的文件")
	}
	if rest, ok := strings.CutPrefix(requested, "file://"); ok {
		requested = rest
	} else if rest, ok := strings.CutPrefix(requested, "sandbox:"); ok {
		requested = rest
	}
	root, err := filepath.Abs(cwd)
	if err != nil {
		return "", errors.New("会话工作目录无效")
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	if !filepath.IsAbs(requested) {
		requested = filepath.Join(root, requested)
	}
	real, err := filepath.EvalSymlinks(requested)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", errors.New("文件不存在或已被移动")
		}
		return "", fmt.Errorf("无法读取文件: %w", err)
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("只能读取会话工作目录内的文件")
	}
	return real, nil
}

// readSessionFileContent reads a preview. It refuses device files and other
// non-regular paths, and reports a binary or oversized file instead of
// streaming it to a phone.
func readSessionFileContent(path string) (sessionFileResult, error) {
	info, err := os.Stat(path)
	if err != nil {
		return sessionFileResult{}, errors.New("文件不存在或已被移动")
	}
	if !info.Mode().IsRegular() {
		return sessionFileResult{}, errors.New("只能预览普通文件")
	}
	f, err := os.Open(path)
	if err != nil {
		return sessionFileResult{}, fmt.Errorf("无法读取文件: %w", err)
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return sessionFileResult{}, fmt.Errorf("无法读取文件: %w", err)
	}
	result := sessionFileResult{Path: path, Size: info.Size()}
	limit := int64(sessionFileTextLimit)
	if mime, ok := sessionImageMIME(path); ok {
		if info.Size() > sessionFileImageLimit {
			return sessionFileResult{}, errors.New("图片超过 8 MiB，无法预览")
		}
		result.Kind, result.MIME = "image", mime
		limit = sessionFileImageLimit
	} else if info.Size() > sessionFileTextLimit {
		result.Truncated = true
	} else {
		result.Kind = "text"
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return sessionFileResult{}, fmt.Errorf("无法读取文件: %w", err)
	}
	if len(data) > int(limit) {
		data = data[:limit]
		result.Truncated = true
		if result.Kind == "text" {
			data = trimPartialRune(data)
		}
	}
	if result.Kind == "image" {
		result.Data = base64.StdEncoding.EncodeToString(data)
		return result, nil
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 || bytes.HasPrefix(data, []byte("%PDF-")) {
		return sessionFileResult{}, errors.New("此文件格式暂不支持内嵌预览")
	}
	result.Kind = "text"
	result.Content = string(data)
	return result, nil
}

// sessionImageMIME names the raster formats the phone can render from a data
// URI. SVG is deliberately absent: RN Image does not draw it.
func sessionImageMIME(path string) (string, bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png", true
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".gif":
		return "image/gif", true
	case ".webp":
		return "image/webp", true
	}
	return "", false
}

func trimPartialRune(data []byte) []byte {
	for i := len(data) - 1; i >= 0 && i >= len(data)-utf8.UTFMax; i-- {
		if utf8.RuneStart(data[i]) {
			if !utf8.FullRune(data[i:]) {
				return data[:i]
			}
			break
		}
	}
	return data
}
