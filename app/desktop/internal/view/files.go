package view

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

type sessionFile struct{ Path, Origin string }

var fileExtension = regexp.MustCompile(`^\.[a-z][a-z0-9]{0,9}$`)

var fileLine = regexp.MustCompile(`(?::[0-9]+(?::[0-9]+)?|#L[0-9]+(?:C[0-9]+)?)$`)

// fileTarget accepts local paths and file/sandbox links. Callers must check
// Session.Remote before accessing the disk, even when a same-named file exists.
func fileTarget(dest, cwd string) (string, bool) {
	dest = strings.TrimSpace(dest)
	if dest == "" || strings.HasPrefix(dest, "#") {
		return "", false
	}
	dest = fileLine.ReplaceAllString(dest, "")
	u, err := url.Parse(dest)
	if err != nil {
		return "", false
	}
	switch u.Scheme {
	case "":
		if u.Host != "" {
			return "", false
		}
	case "file":
		if u.Host != "" && u.Host != "localhost" {
			return "", false
		}
	case "sandbox":
	default:
		return "", false
	}
	path := fileLine.ReplaceAllString(u.Path, "")
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		path = filepath.Join(home, path[2:])
	}
	if path == "" {
		return "", false
	}
	if !filepath.IsAbs(path) {
		if cwd == "" {
			return "", false
		}
		path = filepath.Join(cwd, path)
	}
	return filepath.Clean(path), true
}

func sessionFiles(d *model.Detail) []sessionFile {
	var out []sessionFile
	seen := map[string]bool{}
	add := func(dest, origin string) {
		path, ok := fileTarget(dest, d.Session.CWD)
		if !ok || seen[path] {
			return
		}
		seen[path] = true
		out = append(out, sessionFile{path, origin})
	}
	markdownFiles := func(text, origin string) {
		doc := parser.Parse(text)
		for i := 0; i < doc.Len(); i++ {
			for _, in := range doc.Inlines(i) {
				switch in.Kind {
				case parser.Link, parser.Image:
					add(in.Dest, origin)
				case parser.Code:
					if !strings.ContainsAny(in.Text, "\n\t =(){};*?") && fileExtension.MatchString(filepath.Ext(fileLine.ReplaceAllString(in.Text, ""))) {
						add(in.Text, origin)
					}
				}
			}
		}
	}
	for _, turn := range d.Turns {
		for _, b := range turn.Blocks {
			switch b.Kind {
			case model.BlockUser:
				body, images := splitImageFiles(b.Text)
				for _, path := range images {
					add(path, "用户附件")
				}
				body, files := splitFileAttachments(body)
				for _, path := range files {
					add(path, "用户附件")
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
	return out
}

func splitFileAttachments(text string) (string, []string) {
	return splitPathNote(text, "附件文件：")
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
	s := a.detail.Session
	a.mdKey = a.selected
	a.md = markdown.Options{
		Theme: a.md.Theme, OnLink: a.openMessageLink, Block: a.imageParagraph,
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
}
func (a *App) openMessageLink(dest string) {
	if a.detail == nil {
		return
	}
	if strings.HasPrefix(dest, "#") {
		a.md.Anchor = dest
		a.md.AnchorVersion++
		return
	}
	u, err := url.Parse(dest)
	if err == nil && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "mailto") {
		a.openTarget(dest)
		return
	}
	if path, ok := fileTarget(dest, a.detail.Session.CWD); ok {
		a.openFile(path)
	}
}
func (a *App) openFile(path string) {
	if a.detail == nil {
		return
	}
	if a.detail.Session.Remote {
		a.sendErr = "文件位于远端机器 " + a.detail.Session.Machine + "，可复制路径后在该机器打开"
		return
	}
	if _, err := os.Stat(path); err != nil {
		a.sendErr = "无法打开文件: " + err.Error()
		return
	}
	a.openTarget(path)
}
func (a *App) openTarget(target string) {
	go func() {
		command := "open"
		if runtime.GOOS != "darwin" {
			command = "xdg-open"
		}
		err := exec.Command(command, target).Run()
		if err != nil {
			a.onMain(func() {
				a.sendErr = "打开失败: " + err.Error()
				if a.win != nil {
					a.win.Invalidate()
				}
			})
		}
	}()
}
func (a *App) filesView(c *ui.Context) {
	t := c.Theme()
	if a.filesDetail != a.detail {
		a.files = sessionFiles(a.detail)
		a.filesDetail = a.detail
	}
	files := a.files
	ui.Scroll(c).TrackScroll(&a.fileScroll).Grow(1).Children(func() {
		ui.Column(c).FillWidth().Padding(20, 32).Gap(10).Children(func() {
			ui.Text(c, fmt.Sprintf("会话文件 · %d", len(files))).FontSize(15).Bold()
			ui.Text(c, "来自附件、回复链接和文件编辑记录").FontSize(11).TextColor(t.TextMuted)
			if len(files) == 0 {
				ui.Text(c, "这段对话还没有可识别的文件").FontSize(12).TextColor(t.TextMuted)
			}
			for _, f := range files {
				ui.Column(c).FillWidth().Padding(12).Gap(5).Radius(8).Background(t.Surface).Children(func() {
					ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Icon(c, fileMark).Size(14, 14).TextColor(t.TextMuted)
						ui.Text(c, filepath.Base(f.Path)).FontSize(13).Bold().Grow(1).SingleLine()
						ui.Text(c, f.Origin).FontSize(10).TextColor(t.TextMuted)
						if ui.Button(c, "复制路径").Clicked() {
							c.WriteClipboard(f.Path)
						}
						if !a.detail.Session.Remote {
							if ui.Button(c, "打开").Clicked() {
								a.openFile(f.Path)
							}
						}
					})
					ui.Text(c, f.Path).FontSize(10).TextColor(t.TextMuted).SingleLine().Tooltip(f.Path)
					if a.detail.Session.Remote {
						ui.Text(c, "远端 · "+a.detail.Session.Machine).FontSize(10).TextColor(t.TextMuted)
					} else if _, err := os.Stat(f.Path); err != nil {
						ui.Text(c, "文件已移动或当前不可访问").FontSize(10).TextColor(t.Warning)
					} else if imageExts[strings.ToLower(filepath.Ext(f.Path))] {
						a.messageImages(c, []string{f.Path})
					}
				})
			}
		})
	})
}

// Image paragraphs use the same clickable thumbnails as user attachments.
func (a *App) imageParagraph(c *ui.Context, doc *parser.Document, i int) bool {
	if a.detail == nil || doc.Block(i).Kind != parser.Paragraph {
		return false
	}
	in := doc.Inlines(i)
	var paths []string
	for k := 0; k < len(in); {
		n := in[k]
		if n.Kind == parser.Image {
			path, ok := fileTarget(n.Dest, a.detail.Session.CWD)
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
	a.messageImages(c, paths)
	return true
}
