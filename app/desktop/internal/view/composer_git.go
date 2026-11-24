package view

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/fsnotify/fsnotify"
)

type composerGit struct {
	dir               string
	root, git, branch string
	cancel            context.CancelFunc
}

func (a *App) syncComposerGit(dir string) {
	dir = localWorkingDir(dir)
	if a.composerGit != nil {
		if a.composerGit.dir == dir {
			return
		}
		a.composerGit.cancel()
		a.composerGit = nil
	}
	if a.win == nil || !filepath.IsAbs(dir) {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	state := &composerGit{dir: dir, cancel: cancel}
	a.composerGit = state
	go func() {
		probe, stop := context.WithTimeout(ctx, 3*time.Second)
		root, git, head := composerGitPaths(probe, dir)
		stop()
		if head == "" || ctx.Err() != nil {
			return
		}
		watchLocalPaths(ctx, []string{filepath.Dir(head)}, 1, func(e fsnotify.Event) uint8 {
			if filepath.Clean(e.Name) == head && e.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename|fsnotify.Remove) != 0 {
				return 1
			}
			return 0
		}, func(uint8) {
			branch := composerGitBranch(head)
			mygo.RunOnMain(func() {
				if a.composerGit != state || state.branch == branch {
					return
				}
				state.root, state.git, state.branch = root, git, branch
				a.win.Invalidate()
			})
		})
	}()
}

func composerGitPaths(ctx context.Context, dir string) (root, git, head string) {
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--absolute-git-dir", "--git-path", "HEAD").Output()
	if err != nil {
		return "", "", ""
	}
	paths := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(paths) != 3 || !filepath.IsAbs(paths[0]) || !filepath.IsAbs(paths[1]) || !filepath.IsAbs(paths[2]) {
		return "", "", ""
	}
	return paths[0], paths[1], filepath.Clean(paths[2])
}

func composerGitBranch(head string) string {
	f, err := os.OpenFile(head, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return ""
	}
	ref := strings.TrimSpace(string(body))
	if branch, ok := strings.CutPrefix(ref, "ref: refs/heads/"); ok {
		return branch
	}
	if ref != "" {
		return "游离 HEAD"
	}
	return ""
}

func (a *App) composerWorkspaceLine(c *ui.Context, s model.Session) {
	dir, branch, tip := s.CWD, "", s.CWD
	if dir == "" {
		dir, tip = "目录未上报", "目录未上报"
	}
	if g := a.composerGit; !s.Remote && g != nil && g.dir == localWorkingDir(s.CWD) && g.branch != "" {
		branch = g.branch
		tip += "\nGit 工作树 " + g.root + "\nGit 目录 " + g.git
	} else if a.reviews.key == s.Key && a.reviews.form != nil && a.reviews.form.SourceRevision != nil {
		branch = a.reviews.form.SourceRevision.Branch
		if branch == "" {
			branch = "游离 HEAD"
		}
	}
	ui.Row(c).Grow(1).MinWidth(0).Gap(5).AlignItems(ui.Center).Tooltip(tip).Children(func() {
		color := c.Theme().TextMuted
		ui.Text(c, dir).FontSize(11).TextColor(color).SingleLine().MinWidth(0)
		if branch != "" {
			ui.Text(c, "· "+branch).FontSize(11).TextColor(color).SingleLine().Shrink(0).MaxWidth(155).
				Tooltip(branch + "\n" + tip)
		}
	})
}
