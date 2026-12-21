package view

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// mermaidJSURL is the renderer the desktop downloads once. The window draws
// the SVG as a picture, because its own SVG view leaves text out.
const mermaidJSURL = "https://cdn.jsdelivr.net/npm/mermaid@11.12.2/dist/mermaid.min.js"

// diagram is one mermaid block: the picture, once drawn, and whether the
// user is looking at the source instead.
type diagram struct {
	mu       sync.Mutex
	img      ui.ImageSource
	err      string
	done     bool
	started  bool
	showCode bool
}

var mermaidRenderMu sync.Mutex

func (a *App) diagramFor(source string) *diagram {
	sum := sha256.Sum256([]byte(source))
	key := hex.EncodeToString(sum[:])
	a.diagramMu.Lock()
	defer a.diagramMu.Unlock()
	if a.diagrams == nil {
		a.diagrams = map[string]*diagram{}
	}
	d := a.diagrams[key]
	if d == nil {
		d = &diagram{}
		a.diagrams[key] = d
	}
	return d
}

// ensureDiagram starts drawing source once. A block still being written is
// not drawn: the picture would change on every chunk.
func (a *App) ensureDiagram(source string) *diagram {
	d := a.diagramFor(source)
	d.mu.Lock()
	if d.started {
		d.mu.Unlock()
		return d
	}
	d.started = true
	d.mu.Unlock()
	go func() {
		png, err := renderMermaidPNG(source)
		var img ui.ImageSource
		if err == nil {
			img, err = ui.DecodeImage(png)
		}
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		a.onMain(func() {
			d.mu.Lock()
			d.done = true
			if msg != "" {
				d.err = msg
				d.showCode = true
			} else {
				d.img = img
			}
			d.mu.Unlock()
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
	return d
}

func (d *diagram) snapshot() (img ui.ImageSource, err string, done, showCode bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.img, d.err, d.done, d.showCode
}

func (d *diagram) setCode(on bool) {
	d.mu.Lock()
	d.showCode = on
	d.mu.Unlock()
}

// mermaidBlock draws a fenced mermaid block as a picture, with the source
// one toggle away. A block that is still streaming stays as source.
func (a *App) mermaidBlock(c *ui.Context, b *markdown.CodeBlockView) {
	if b.Open {
		markdown.DefaultCodeBlock(c, b)
		return
	}
	source := strings.TrimRight(b.Code(), "\n")
	d := a.ensureDiagram(source)
	img, errText, done, showCode := d.snapshot()
	t := c.Theme()
	ui.Column(c).FillWidth().Radius(8).Border(1, t.Border).Clip().Children(func() {
		ui.Row(c).FillWidth().Gap(4).AlignItems(ui.Center).Padding(6, 8).Children(func() {
			a.diagramChoice(c, d, "图片", !showCode, false)
			a.diagramChoice(c, d, "代码", showCode, true)
			ui.Spacer(c)
			if !showCode && img != nil {
				zoom := ui.ButtonBase(c).Height(24).Padding(0, 7).Gap(4).Radius(6).
					AlignItems(ui.Center).Label("放大查看").Tooltip("放大查看流程图")
				if zoom.Hovered() {
					zoom.Background(tint(t.Text, 0.06))
				}
				zoom.Children(func() {
					ui.Icon(c, expandMark).Size(12, 12).TextColor(t.TextMuted)
					ui.Text(c, "放大").FontSize(11).TextColor(t.TextMuted).SingleLine()
				})
				if zoom.Clicked() {
					a.openSourceImageLightbox("Mermaid 流程图", img)
				}
			}
			b.CopyButton(c)
		})
		switch {
		case showCode || img == nil:
			if !showCode && !done {
				ui.Text(c, "正在绘制…").FontSize(11).TextColor(t.TextMuted).Padding(0, 8, 6, 8)
			}
			if errText != "" {
				ui.Text(c, errText).FontSize(11).TextColor(t.Danger).Padding(0, 8, 6, 8)
			}
			b.Body(c)
		default:
			w, h := ui.ImageSize(img)
			box := ui.Row(c).FillWidth().Padding(8).Cursor(ui.CursorZoomIn).Tooltip("点击放大查看流程图")
			box.Children(func() {
				ui.Image(c, img).Width(min(w, 800)).MaxWidthPercent(100).
					AspectRatio(w / h).Fit(ui.Contain).Label("Mermaid 流程图")
			})
			if box.Clicked() {
				a.openSourceImageLightbox("Mermaid 流程图", img)
			}
		}
	})
}

func (a *App) diagramChoice(c *ui.Context, d *diagram, label string, on, code bool) {
	t := c.Theme()
	el := ui.Text(c, label).FontSize(11).Padding(3, 8).Radius(6)
	if on {
		el.FontWeight(600).TextColor(t.Text).Background(t.Surface).Border(1, t.Border)
	} else {
		el.TextColor(t.TextMuted)
		if el.Hovered() {
			el.Background(tint(t.Text, 0.05))
		}
	}
	if el.Clicked() && !on {
		d.setCode(code)
	}
}

func chromeBin() string {
	if runtime.GOOS == "darwin" {
		p := "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func mermaidJS() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "oneagent", "mermaid-11.12.2.min.js")
	if info, err := os.Stat(path); err == nil && info.Size() > 100_000 {
		return path, nil
	}
	if err = os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mermaidJSURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载流程图组件失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载流程图组件失败: %s", resp.Status)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "mermaid-*.js")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	_, copyErr := io.Copy(tmp, io.LimitReader(resp.Body, 8<<20))
	closeErr := tmp.Close()
	if copyErr != nil || closeErr != nil {
		os.Remove(tmpName)
		if copyErr != nil {
			return "", copyErr
		}
		return "", closeErr
	}
	if err = os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return "", err
	}
	return path, nil
}

func mermaidHTML(jsURL, source string) (string, error) {
	quoted, err := json.Marshal(source)
	if err != nil {
		return "", err
	}
	return `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline' file:; style-src 'unsafe-inline'; img-src data:; font-src data:; base-uri 'none'; form-action 'none'">
<style>
  html, body { margin: 0; background: #fff; }
  #wrap { display: inline-block; padding: 16px; }
</style>
</head>
<body>
<div id="wrap"><pre id="src" class="mermaid"></pre></div>
<script src="` + jsURL + `"></script>
<script>
const code = ` + string(quoted) + `;
const src = document.getElementById("src");
src.textContent = code.replace(/\\n/g, "<br>");
mermaid.initialize({ startOnLoad: false, theme: "neutral", securityLevel: "strict", fontFamily: "PingFang SC, sans-serif" });
mermaid.run({ nodes: [src] }).then(() => {
  const svg = document.querySelector("svg");
  if (!svg) return;
  const vb = svg.viewBox.baseVal;
  svg.style.maxWidth = "none";
  svg.style.width = vb.width + "px";
  svg.style.height = vb.height + "px";
  const box = document.getElementById("wrap").getBoundingClientRect();
  document.documentElement.dataset.w = Math.ceil(box.width);
  document.documentElement.dataset.h = Math.ceil(box.height);
});
</script>
</body>
</html>`, nil
}

var (
	mermaidWidth  = regexp.MustCompile(`data-w="(\d+)"`)
	mermaidHeight = regexp.MustCompile(`data-h="(\d+)"`)
)

func renderMermaidPNG(source string) ([]byte, error) {
	bin := chromeBin()
	if bin == "" {
		return nil, errors.New("没有找到 Chrome，流程图仍显示源码")
	}
	js, err := mermaidJS()
	if err != nil {
		return nil, err
	}
	jsURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(js)}).String()
	page, err := mermaidHTML(jsURL, source)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "oneagent-mermaid-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	htmlPath := filepath.Join(dir, "index.html")
	if err = os.WriteFile(htmlPath, []byte(page), 0o600); err != nil {
		return nil, err
	}
	pageURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(htmlPath)}).String()

	mermaidRenderMu.Lock()
	defer mermaidRenderMu.Unlock()

	dom, err := runChrome(bin, dir, "--virtual-time-budget=15000", "--dump-dom", pageURL)
	if err != nil {
		return nil, err
	}
	w, h, ok := mermaidSize(dom)
	if !ok {
		return nil, errors.New("流程图没有画出来")
	}
	pngPath := filepath.Join(dir, "diagram.png")
	if _, err = runChrome(bin, dir,
		"--hide-scrollbars",
		"--force-device-scale-factor=1",
		"--virtual-time-budget=15000",
		"--window-size="+strconv.Itoa(w)+","+strconv.Itoa(h),
		"--screenshot="+pngPath,
		pageURL,
	); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(pngPath)
	if err != nil {
		return nil, err
	}
	if len(data) < 32 {
		return nil, errors.New("流程图没有画出来")
	}
	return data, nil
}

func mermaidSize(dom []byte) (w, h int, ok bool) {
	mw, mh := mermaidWidth.FindSubmatch(dom), mermaidHeight.FindSubmatch(dom)
	if mw == nil || mh == nil {
		return 0, 0, false
	}
	w, errW := strconv.Atoi(string(mw[1]))
	h, errH := strconv.Atoi(string(mh[1]))
	if errW != nil || errH != nil || w < 20 || h < 20 || w > 6000 || h > 8000 {
		return 0, 0, false
	}
	return w, h, true
}

func runChrome(bin, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	base := []string{
		"--headless=new", "--disable-gpu", "--no-first-run", "--disable-extensions",
		"--user-data-dir=" + filepath.Join(dir, "profile-"+strconv.Itoa(len(args))),
	}
	cmd := exec.CommandContext(ctx, bin, append(base, args...)...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errOut.String())
		if msg == "" {
			msg = err.Error()
		}
		if len(msg) > 240 {
			msg = msg[len(msg)-240:]
		}
		return nil, fmt.Errorf("绘制流程图失败: %s", msg)
	}
	return out.Bytes(), nil
}
