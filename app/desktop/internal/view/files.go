package view

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

type sessionFile struct{ Path, Origin string }

var fileExtension = regexp.MustCompile(`^\.[a-z][a-z0-9]{0,9}$`)

var fileLine = regexp.MustCompile(`(?::([0-9]+)(?::[0-9]+)?|#L([0-9]+)(?:C[0-9]+)?)$`)

func splitFileLine(path string) (string, int) {
	match := fileLine.FindStringSubmatchIndex(path)
	if match == nil {
		return path, 0
	}
	start, end := match[2], match[3]
	if start < 0 {
		start, end = match[4], match[5]
	}
	line, err := strconv.Atoi(path[start:end])
	if err != nil {
		line = 0
	}
	return path[:match[0]], line
}

func localWorkingDir(path string) string {
	if relative, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, relative)
		}
	}
	return path
}

// fileTarget accepts local paths and file/sandbox links. Callers must check
// Session.Remote before accessing the disk, even when a same-named file exists.
func fileTarget(dest, cwd string) (string, bool) {
	path, _, ok := fileTargetAtLine(dest, cwd)
	return path, ok
}

func fileTargetAtLine(dest, cwd string) (string, int, bool) {
	return resolveFileTarget(dest, cwd, false)
}

func resolveFileTarget(dest, cwd string, remote bool) (string, int, bool) {
	dest = strings.TrimSpace(dest)
	if dest == "" || strings.HasPrefix(dest, "#") {
		return "", 0, false
	}
	dest, line := splitFileLine(dest)
	u, err := url.Parse(dest)
	if err != nil {
		return "", 0, false
	}
	switch u.Scheme {
	case "":
		if u.Host != "" {
			return "", 0, false
		}
	case "file":
		if u.Host != "" && u.Host != "localhost" {
			return "", 0, false
		}
	case "sandbox":
		if u.Host != "" {
			return "", 0, false
		}
	default:
		return "", 0, false
	}
	path, pathLine := splitFileLine(u.Path)
	if line == 0 {
		line = pathLine
	}
	if remote && strings.HasPrefix(path, "~/") {
		return path, line, true
	}
	path = localWorkingDir(path)
	if strings.HasPrefix(path, "~/") {
		return "", 0, false
	}
	if path == "" {
		return "", 0, false
	}
	if !filepath.IsAbs(path) {
		if cwd == "" {
			return "", 0, false
		}
		path = filepath.Join(cwd, path)
	}
	return filepath.Clean(path), line, true
}

type sessionFileRef struct {
	dest, origin string
	plain        bool
}

// Snapshot the references on the UI thread. The model can change while
// the worker verifies local paths.
func sessionFileRefs(d *model.Detail) []sessionFileRef {
	var refs []sessionFileRef
	add := func(dest, origin string) {
		refs = append(refs, sessionFileRef{dest: dest, origin: origin})
	}
	markdownFiles := func(text, origin string) {
		doc := parser.Parse(text)
		for i := 0; i < doc.Len(); i++ {
			in := doc.Inlines(i)
			for k := 0; k < len(in); k++ {
				n := in[k]
				switch n.Kind {
				case parser.Link, parser.Image:
					add(n.Dest, origin)
					k = max(k, n.Next-1)
				case parser.Code:
					if origin == "工具输出" || !inlineFileCandidate(n.Text) {
						continue
					}
					bare, _ := splitFileLine(n.Text)
					if hasRecognizedFileExt(bare) {
						add(n.Text, origin)
					} else if !d.Session.Remote {
						refs = append(refs, sessionFileRef{n.Text, origin, true})
					}
				case parser.Text:
					if d.Session.Remote || origin == "工具输出" {
						continue
					}
					for _, sp := range findPlainFileSpans(n.Text) {
						refs = append(refs, sessionFileRef{n.Text[sp.start:sp.end], origin, true})
					}
				}
			}
		}
	}
	for _, turn := range d.Turns {
		for _, b := range turn.Blocks {
			if b.Streaming {
				continue
			}
			switch b.Kind {
			case model.BlockUser:
				body, images, files, _ := promptAttachments(b)
				for _, path := range images {
					add(path, "用户附件")
				}
				for _, path := range files {
					add(path, "用户附件")
				}
				if len(b.Parts) > 0 {
					// Image source paths are local metadata in Text, not in the public parts.
					body = promptText(b.Text)
				}
				markdownFiles(body, "用户附件")
			case model.BlockAssistant:
				markdownFiles(b.Text, "助手回复")
			case model.BlockTool:
				if b.Tool == nil || b.Tool.IsError {
					continue
				}
				tool := b.Tool
				if tool.Kind == model.ToolWrite || tool.Kind == model.ToolEdit {
					add(tool.Path, "创建或修改")
				} else if tool.Kind == model.ToolRead {
					add(tool.Path, "读取")
				}
				markdownFiles(tool.Output, "工具输出")
				var patch string
				if json.Unmarshal([]byte(tool.Input), &patch) != nil {
					var input struct {
						Patch   string `json:"patch"`
						Input   string `json:"input"`
						Changes []struct {
							Path string `json:"path"`
						} `json:"changes"`
					}
					_ = json.Unmarshal([]byte(tool.Input), &input)
					patch = input.Patch + "\n" + input.Input
					for _, change := range input.Changes {
						add(change.Path, "创建或修改")
					}
				}
				for _, line := range strings.Split(patch, "\n") {
					for _, prefix := range []string{"*** Add File: ", "*** Update File: ", "*** Move to: "} {
						if path, ok := strings.CutPrefix(line, prefix); ok {
							add(path, "创建或修改")
						}
					}
				}
			}
		}
	}
	return refs
}

func resolveSessionFiles(s model.Session, refs []sessionFileRef, roots []string) []sessionFile {
	out := []sessionFile{}
	seen := map[string]bool{}
	for _, ref := range refs {
		path, _, ok := resolveFileTarget(ref.dest, s.CWD, s.Remote)
		if ref.plain {
			if s.Remote || len(roots) == 0 {
				continue
			}
			path, _, _, ok = fileLookup(statLocalFile).plain(ref.dest, roots, false)
		} else if ok && !s.Remote {
			path = workspaceFileTarget(ref.dest, path, roots)
		}
		if !ok || seen[path] {
			continue
		}
		seen[path] = true
		out = append(out, sessionFile{path, ref.origin})
	}
	return out
}

func (a *App) loadSessionFiles(d *model.Detail, done func([]sessionFile)) {
	s, refs, roots := d.Session, sessionFileRefs(d), a.sessionFileRoots(d.Session)
	a.background(func() {
		files := resolveSessionFiles(s, refs, roots)
		a.onMain(func() {
			done(files)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}

func splitPathNote(text, header string) (string, []string) {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != header {
			continue
		}
		end := i + 1
		var paths []string
		for end < len(lines) {
			line := strings.TrimSpace(lines[end])
			if !strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "* ") {
				break
			}
			if path := strings.TrimSpace(line[2:]); path != "" {
				paths = append(paths, path)
			}
			end++
		}
		if len(paths) == 0 {
			return text, nil
		}
		return strings.TrimSpace(strings.Join(append(append([]string{}, lines[:i]...), lines[end:]...), "\n")), paths
	}
	return text, nil
}

func (a *App) configureMarkdown() {
	if a.detail == nil || a.mdKey == a.selected {
		return
	}
	a.mdKey = a.selected
	a.configureMarkdownFor(&a.md, a.detail.Session)
}

func (a *App) configureMarkdownFor(options *markdown.Options, s model.Session) {
	*options = markdown.Options{
		Theme: a.md.Theme,
		OnLink: func(dest string) {
			a.openMessageLink(options, s, dest)
		},
		LinkIcon: func(dest string, size float32) (markdown.InlineObject, bool) {
			if a.theme == paperPalette || options.Theme == nil || !options.ShareSelection {
				return markdown.InlineObject{}, false
			}
			if _, ok := fileTarget(dest, s.CWD); !ok {
				return markdown.InlineObject{}, false
			}
			color := options.Theme.Link
			return markdown.InlineObject{
				Width: size + 3, Height: size * 0.8, Depth: size * 0.2,
				Draw: func(p *ui.Painter, r ui.Rect) {
					r.W = size
					p.Icon(fileMark, r, color)
				},
			}, true
		},
		Block: func(c *ui.Context, doc *parser.Document, i int) bool {
			return a.imageParagraph(c, s, doc, i)
		},
		ShareSelection: true,
		Code: map[string]func(*ui.Context, *markdown.CodeBlockView){
			"mermaid": a.mermaidBlock,
		},
		LoadImage: func(dest string) (ui.ImageSource, error) {
			if s.Remote {
				return nil, os.ErrNotExist
			}
			path, ok := fileTarget(dest, s.CWD)
			if !ok {
				return nil, os.ErrNotExist
			}
			return markdown.FileImages("")(path)
		},
	}
	if !s.Remote {
		if filepath.IsAbs(localWorkingDir(s.CWD)) || s.Workspace != "" {
			options.CodeLink = func(code string) (string, bool) {
				if !inlineFileCandidate(code) {
					return "", false
				}
				bare, _ := splitFileLine(strings.TrimSpace(code))
				allowDir := strings.Contains(bare, "/") || strings.EqualFold(filepath.Ext(bare), ".app")
				absPath, line, ok := fileLookup(a.localFileStat).resolve(code, a.sessionFileRoots(s), allowDir)
				if !ok {
					return "", false
				}
				return localFileURL(absPath, line), true
			}
		}
	}
	fileCode := options.CodeLink
	options.CodeLink = func(code string) (string, bool) {
		if _, ok := parseSessionLink(code); ok {
			return code, true
		}
		if fileCode != nil {
			return fileCode(code)
		}
		return "", false
	}
	applyMathOptions(options)
}
func (a *App) openMessageLink(options *markdown.Options, s model.Session, dest string) {
	if strings.HasPrefix(dest, "#") {
		options.Anchor = dest
		options.AnchorVersion++
		return
	}
	if a.openSessionLink(s, dest) {
		return
	}
	u, err := url.Parse(dest)
	if err == nil && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "mailto") {
		a.openTarget(dest)
		return
	}
	path, line, ok := resolveFileTarget(dest, s.CWD, s.Remote)
	if !ok {
		return
	}
	a.withMessagePath(s, dest, path, func(target string) { a.openSessionFileAtLine(s, target, line) })
}

// Resolve relative Markdown links the same way for click, copy and reveal.
// Only a multi-directory local workspace needs a filesystem lookup.
func (a *App) withMessagePath(s model.Session, dest, path string, action func(string)) {
	roots := a.sessionFileRoots(s)
	if len(roots) < 2 || dest == "" || filepath.IsAbs(dest) || strings.Contains(dest, "://") || strings.HasPrefix(dest, "sandbox:") {
		action(path)
		return
	}
	a.fileRequest++
	request, scope, pane := a.fileRequest, a.fileScope(), a.filePane
	a.background(func() {
		target := workspaceFileTarget(dest, path, roots)
		a.onMain(func() {
			if a.fileRequest == request && scope == a.fileScope() && pane == a.filePane {
				action(target)
			}
		})
	})
}

func (a *App) bindMessageLinks(c *ui.Context, o *markdown.Options, s model.Session) {
	if o.OnLink == nil {
		o.OnLink = func(dest string) { a.openMessageLink(o, s, dest) }
	}
	o.LinkMenu = func(m *ui.Menu, dest string) {
		if _, ok := parseSessionLink(dest); ok {
			if m.Item("打开会话").Chosen() {
				a.openSessionLink(s, dest)
			}
			if m.Item("复制链接").Chosen() {
				c.WriteClipboard(dest)
			}
			m.Separator()
		} else if path, line, ok := resolveFileTarget(dest, s.CWD, s.Remote); ok {
			a.messageFileMenu(c, m, s, dest, path, line)
			return
		} else if u, err := url.Parse(dest); err == nil && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "mailto") {
			if m.Item("打开链接").Chosen() {
				a.openTarget(dest)
			}
			if m.Item("复制链接").Chosen() {
				c.WriteClipboard(dest)
			}
			m.Separator()
		}
		m.EditItems()
	}
}

func (a *App) messageFileMenu(c *ui.Context, m *ui.Menu, s model.Session, dest, path string, line int) {
	if !s.Remote && m.Item("打开文件").Tooltip(path).Chosen() {
		a.withMessagePath(s, dest, path, func(target string) { a.openSessionFileAtLine(s, target, line) })
	}
	if m.Item("复制路径").Tooltip(path).Chosen() {
		a.withMessagePath(s, dest, path, func(target string) { c.WriteClipboard(target) })
	}
	if s.Remote || !filepath.IsAbs(path) {
		return
	}
	if m.Item(revealFileLabel()).Chosen() {
		a.withMessagePath(s, dest, path, a.revealFile)
	}
}

func revealFileLabel() string {
	if runtime.GOOS == "darwin" {
		return "在 Finder 中显示"
	}
	return "打开所在文件夹"
}

func (a *App) revealFile(path string) {
	if !filepath.IsAbs(path) {
		return
	}
	if runtime.GOOS == "darwin" {
		a.runDesktopCommand(exec.Command("open", "-R", path))
	} else {
		a.openTarget(filepath.Dir(path))
	}
}

func (a *App) openFile(path string) {
	if a.detail == nil {
		return
	}
	a.openSessionFile(a.detail.Session, path)
}

func (a *App) openSessionFile(s model.Session, path string) *filePanel {
	return a.openSessionFileAtLine(s, path, 0)
}

func (a *App) openSessionFileAtLine(s model.Session, path string, line int) *filePanel {
	a.fileRequest++
	if s.Remote {
		a.sendErr = "文件位于远端机器 " + s.Machine + "，可复制路径后在该机器打开"
		return nil
	}
	if a.openLocalMedia(path) {
		return nil
	}
	return a.openFileInPane(s, path, line)
}

func (a *App) openFileInPane(s model.Session, path string, line int) *filePanel {
	if s.Remote {
		return nil
	}
	// A document needs the same pane as the side chat. Preserve its draft.
	if a.btwVisible() {
		a.btw.collapsed = true
	}
	if a.board != nil && a.board.preview != nil && a.board.preview.session.Key == s.Key {
		a.closeBoard()
	}
	a.dismissResultForFile()
	a.rememberPaperPlace()
	a.readingSession = ""
	p := a.filePane
	origin := ""
	if s.Key != a.selected {
		origin = s.Key
	}
	if p == nil || p.scope != a.fileScope() || p.origin.Key != origin || p.standalone {
		p = a.showConversationFiles(s)
		// Message links and attachments open a preview alone. A directory
		// the user explicitly opened alongside it stays where it was.
		p.listCollapsed = true
		if !s.Remote {
			p.mode = workspaceFiles
		}
	}
	a.readPathInPane(p, filepath.Clean(path), false, line)
	return p
}

// Media opens above or outside the session without disturbing the current
// right pane. Callers check the owning machine before dispatching local paths.
func (a *App) openLocalMedia(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	if isImagePath(path) || ext == ".svg" {
		a.openLocalImage(path)
		return true
	}
	if opensWithSystem(ext) {
		target, err := filepath.Abs(path)
		if err != nil {
			a.sendErr = err.Error()
			return true
		}
		a.openTarget(localFileURL(target, 0))
		return true
	}
	return false
}

// Use a narrow set of formats the text pane cannot render. In particular,
// an unknown binary or script must not be launched by clicking a chat link.
func opensWithSystem(ext string) bool {
	switch ext {
	case ".app":
		return runtime.GOOS == "darwin"
	case ".html", ".htm", ".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".pages", ".numbers", ".odt", ".ods", ".odp", ".rtf", ".epub", ".mp4", ".m4v", ".mov", ".webm", ".mkv", ".mp3", ".m4a", ".wav", ".flac", ".aac":
		return true
	}
	return false
}

func (a *App) dismissResultForFile() {
	if a.results.panel != nil {
		a.closeTurnResult()
	}
}

func (a *App) openTarget(target string) {
	command := "open"
	if runtime.GOOS != "darwin" {
		command = "xdg-open"
	}
	a.runDesktopCommand(exec.Command(command, target))
}

func (a *App) runDesktopCommand(cmd *exec.Cmd) {
	a.background(func() {
		if err := cmd.Run(); err != nil {
			a.onMain(func() {
				a.sendErr = "打开失败：" + err.Error()
				a.invalidate()
			})
		}
	})
}

// Image paragraphs use the same clickable thumbnails as user attachments.
func (a *App) imageParagraph(c *ui.Context, s model.Session, doc *parser.Document, i int) bool {
	if doc.Block(i).Kind != parser.Paragraph {
		return false
	}
	in := doc.Inlines(i)
	var paths []string
	for k := 0; k < len(in); {
		n := in[k]
		if n.Kind == parser.Image {
			path, ok := fileTarget(n.Dest, s.CWD)
			if !ok {
				return false
			}
			paths = append(paths, path)
			k = n.Next
		} else if (n.Kind == parser.Text && strings.TrimSpace(n.Text) == "") || n.Kind == parser.SoftBreak || n.Kind == parser.LineBreak {
			k++
		} else {
			return false
		}
	}
	if len(paths) == 0 {
		return false
	}
	a.messageImages(c, s, paths)
	return true
}
