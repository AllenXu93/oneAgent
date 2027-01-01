//go:build darwin || linux

package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Keep the file on its original volume, with its mode, extended attributes
// and sidecars intact. The name no longer matches the CLI transcript convention.
// A restore never overwrites a replacement transcript created outside oneAgent.
const archivedSuffix = ".oneagent-archived"

func (d claudeDriver) SetArchived(ctx context.Context, t ArchiveTarget, archived bool) error {
	if t.Root == "" {
		t.Root = envValue(t.Env, "CLAUDE_CONFIG_DIR")
	}
	if t.Root == "" {
		t.Root = d.Sessions().DefaultRoot()
	}
	return archiveFile(ctx, t, archived, "projects", func(name string) bool { return name == t.NativeID+".jsonl" })
}

func (d piDriver) SetArchived(ctx context.Context, t ArchiveTarget, archived bool) error {
	if t.Root == "" {
		t.Root = envValue(t.Env, "PI_CODING_AGENT_SESSION_DIR")
	}
	if dir := envValue(t.Env, "PI_CODING_AGENT_DIR"); t.Root == "" && dir != "" {
		t.Root = filepath.Join(dir, "sessions")
	}
	if t.Root == "" {
		t.Root = d.Sessions().DefaultRoot()
	}
	return archiveFile(ctx, t, archived, ".", func(name string) bool {
		_, id, ok := strings.Cut(name, "_")
		return ok && id == t.NativeID+".jsonl"
	})
}

func (d grokDriver) SetArchived(ctx context.Context, t ArchiveTarget, archived bool) error {
	if t.Root == "" {
		t.Root = envValue(t.Env, "GROK_HOME")
	}
	if t.Root == "" {
		t.Root = d.Sessions().DefaultRoot()
	}
	return archiveFile(ctx, t, archived, "sessions", nil)
}

func archiveFile(ctx context.Context, t ArchiveTarget, archived bool, tree string, match func(string) bool) error {
	if !filepath.IsAbs(t.Root) || !filepath.IsLocal(t.NativeID) || t.NativeID == "." || filepath.Base(t.NativeID) != t.NativeID {
		return errors.New("无效的会话路径")
	}
	root, err := os.OpenRoot(t.Root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} // only managed history remains
	if err != nil {
		return err
	}
	defer root.Close()
	read := func(path string) ([]os.DirEntry, error) {
		dir, err := root.Open(path)
		if err != nil {
			return nil, err
		}
		defer dir.Close()
		return dir.ReadDir(-1)
	}
	dirs, err := read(tree)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var path string
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !dir.IsDir() {
			continue
		}
		base := filepath.Join(tree, dir.Name())
		if match == nil {
			// Grok keeps the transcript inside a directory named by the ID.
			base = filepath.Join(base, t.NativeID)
			info, err := root.Lstat(base)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return errors.New("无效的 Grok 会话目录")
			}
		}
		files, err := read(base)
		if err != nil {
			return err
		}
		for _, entry := range files {
			name := strings.TrimSuffix(entry.Name(), archivedSuffix)
			if (match == nil && name != "chat_history.jsonl") || (match != nil && !match(name)) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return errors.New("会话记录不是普通文件")
			}
			if path != "" {
				return fmt.Errorf("会话 %s 存在多份记录，无法安全归档或恢复", t.NativeID)
			}
			path = filepath.Join(base, entry.Name())
		}
	}
	if path == "" || strings.HasSuffix(path, archivedSuffix) == archived {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	parent, err := root.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer parent.Close()
	fd := int(parent.Fd())
	old := filepath.Base(path)
	next := strings.TrimSuffix(old, archivedSuffix)
	if archived {
		next += archivedSuffix
	}
	var info unix.Stat_t
	if err = unix.Fstatat(fd, old, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG {
		return errors.New("无效的会话文件")
	}
	return renameArchived(fd, old, next)
}
