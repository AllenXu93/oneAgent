package view

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
)

type toolboxGit struct {
	branch, remote, upstream, sync string
	changed, staged, unstaged      int
}
type toolboxDocument struct{ label, path, text string }
type toolboxLocal struct {
	catalog       map[string]catalogEntry
	git           toolboxGit
	rules, memory []toolboxDocument
}

type environmentLoad struct {
	cancel context.CancelFunc
}

func (b *sessionToolbox) stopEnvironment() {
	if b.environment != nil {
		b.environment.cancel()
		b.environment = nil
	}
}

func (b *sessionToolbox) loadLocal(a *App, s model.Session) {
	b.stopEnvironment()
	ctx, cancel := context.WithCancel(context.Background())
	job := &environmentLoad{cancel: cancel}
	b.environment = job
	src, _ := a.src.(workspaceRulesSource)
	a.resultTask(ctx, func(ctx context.Context) {
		defer cancel()
		info := inspectToolbox(ctx, s)
		if ctx.Err() != nil {
			return
		}
		// Publish local data without waiting for the workspace service.
		a.onMain(func() {
			if b.environment == job {
				b.local = info
				a.invalidate()
			}
		})
		if src == nil || s.WorkspaceGroupID == "" {
			return
		}
		read, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		rules, err := src.WorkspaceRules(read, daemonapi.WorkspaceRulesAction{PreviewID: s.WorkspaceGroupID})
		if err != nil || ctx.Err() != nil {
			return
		}
		if text := rules.ForCLI(s.Engine); text != "" {
			name := homeFirstText(s.WorkspaceGroup, s.Workspace, s.WorkspaceGroupID)
			doc := toolboxDocument{"工作区指令", name + " · " + engineLabel(s.Engine), text}
			a.onMain(func() {
				if b.environment == job {
					info.rules = append(info.rules, doc)
					a.invalidate()
				}
			})
		}
	})
}

func inspectToolbox(ctx context.Context, s model.Session) *toolboxLocal {
	info := &toolboxLocal{}
	if s.Remote || ctx.Err() != nil {
		return info
	}
	dir := localWorkingDir(s.CWD)
	root := ""
	if filepath.IsAbs(dir) {
		// Git reports a physical root even when the session entered the
		// same directory through a symlink (notably /var on macOS).
		if physical, err := filepath.EvalSymlinks(dir); err == nil {
			dir = physical
		}
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		root, _, _ = composerGitPaths(probe, dir)
		if root != "" {
			cmd := exec.CommandContext(probe, "git", "--no-optional-locks", "-C", dir, "-c", "core.fsmonitor=false", "status", "--porcelain=v2", "--branch", "--untracked-files=normal", "--ignore-submodules=all")
			if out, err := cmd.Output(); err == nil {
				info.git = parseToolboxStatus(string(out))
				info.git.remote = workspace.GitRemote(dir)
			}
		}
	}
	if ctx.Err() != nil {
		return info
	}
	home := ""
	if driver, err := engine.Lookup(s.Engine); err == nil && driver.Sessions() != nil {
		home = driver.Sessions().DefaultRoot()
	}
	// Inspect both instruction families independently of the active agent.
	for _, id := range []string{"codex", "claude"} {
		driver, err := engine.Lookup(id)
		if err != nil || driver.Sessions() == nil {
			continue
		}
		base := driver.Sessions().DefaultRoot()
		if id == "claude" {
			info.addDoc(base, "CLAUDE.md", "全局指令")
		} else {
			info.agentRules(base, "全局指令")
			if s.Engine == "codex" {
				info.catalog = readAppCatalog(base)
			}
		}
	}
	switch s.Engine {
	case "claude":
		// Claude associates the project's memory with its encoded workspace path.
		if filepath.IsAbs(dir) {
			project := dir
			if root != "" {
				project = root
			}
			info.addDoc(home, filepath.Join("projects", claudeProjectKey.ReplaceAllString(project, "-"), "memory", "MEMORY.md"), "项目记忆")
		}
	case "codex":
		info.addDoc(home, "memories/MEMORY.md", "全局记忆")
	case "pi":
		if home != "" {
			info.addDoc(filepath.Dir(home), "AGENTS.md", "全局指令")
		}
	}
	if rel, err := filepath.Rel(root, dir); root != "" && err == nil && (rel == "." || filepath.IsLocal(rel)) {
		current := root
		info.projectRules(current, s.Engine)
		if rel != "." {
			for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
				current = filepath.Join(current, part)
				info.projectRules(current, s.Engine)
			}
		}
	} else {
		info.projectRules(dir, s.Engine)
	}
	info.addDoc(dir, "MEMORY.md", "项目记忆")
	return info
}

var claudeProjectKey = regexp.MustCompile("[^a-zA-Z0-9]")

func (d *toolboxLocal) agentRules(dir, label string) {
	d.addDoc(dir, "AGENTS.override.md", label)
	d.addDoc(dir, "AGENTS.md", label)
	d.addDoc(dir, "AGENT.md", label)
}

func (d *toolboxLocal) projectRules(dir, id string) {
	if id != "claude" {
		d.agentRules(dir, "项目指令")
	}
	d.addDoc(dir, "CLAUDE.md", "项目指令")
	d.addDoc(dir, ".claude/CLAUDE.md", "项目指令")
	d.addDoc(dir, "CLAUDE.local.md", "项目指令")
	if id == "claude" {
		d.agentRules(dir, "项目指令")
	}
}

func (d *toolboxLocal) addDoc(base, name, label string) bool {
	if !filepath.IsAbs(base) {
		return false
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return false
	}
	defer root.Close()
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return false
	}
	const limit = 128 << 10
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(raw) == 0 {
		return false
	}
	text := strings.TrimSpace(string(raw))
	if len(raw) > limit {
		text = strings.ToValidUTF8(string(raw[:limit]), "") + "\n…（仅显示前 128 KiB）"
	}
	if text == "" || !utf8.ValidString(text) {
		return false
	}
	doc := toolboxDocument{label, filepath.Join(base, name), text}
	if strings.HasSuffix(label, "记忆") {
		d.memory = append(d.memory, doc)
	} else {
		d.rules = append(d.rules, doc)
	}
	return true
}
func (d *toolboxLocal) ruleLabel() string {
	var labels []string
	for _, doc := range d.rules {
		label := strings.TrimSuffix(doc.label, "指令")
		if len(labels) == 0 || labels[len(labels)-1] != label {
			labels = append(labels, label)
		}
	}
	return strings.Join(labels, " · ")
}

func parseToolboxStatus(out string) (g toolboxGit) {
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.HasPrefix(line, "# branch.head "):
			g.branch = strings.TrimPrefix(line, "# branch.head ")
			if g.branch == "(detached)" {
				g.branch = "游离 HEAD"
			}
		case strings.HasPrefix(line, "# branch.upstream "):
			g.upstream = strings.TrimPrefix(line, "# branch.upstream ")
			g.sync = "未知"
		case strings.HasPrefix(line, "# branch.ab "):
			var ahead, behind int
			if n, _ := fmt.Sscanf(line, "# branch.ab +%d -%d", &ahead, &behind); n == 2 {
				g.sync = fmt.Sprintf("领先 %d · 落后 %d", ahead, behind)
			}
		case strings.HasPrefix(line, "? "):
			g.changed++
			g.unstaged++
		case len(line) >= 4 && (line[0] == '1' || line[0] == '2' || line[0] == 'u'):
			g.changed++
			if line[2] != '.' {
				g.staged++
			}
			if line[3] != '.' {
				g.unstaged++
			}
		}
	}
	return g
}
