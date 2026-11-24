package view

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/turnresult"
	"github.com/AllenXu93/oneAgent/turnreview"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

type resultReader interface {
	TurnResult(context.Context, turnresult.Request) (turnresult.Reply, error)
	TurnAttachment(context.Context, string, string, bool) (turnresult.Content, error)
}

type resultState struct {
	panel      *turnResultPanel
	preview    *resultPreview
	thumbs     *resultThumbnails
	summaryKey string
	summaries  map[string]turnresult.Reply
	denied     string
	reveal     string
}

type turnResultPanel struct {
	key, turn string
	running   bool
	ctx       context.Context
	cancel    context.CancelFunc
	drawer    bool

	summary     turnresult.Reply
	summaryBusy bool
	summaryErr  string
	summaryGen  uint64
	nextSummary time.Time
	infoScroll  ui.ScrollState

	files         []turnreview.File
	filesLoaded   bool
	filesBusy     bool
	filesErr      string
	nextOffset    int
	hasMore       bool
	selected      turnreview.File
	patch         *turnreview.Patch
	diff          *editor.DiffState
	patchBusy     bool
	patchErr      string
	reviewVersion string

	mutating bool
	assetErr string
}

func (a *App) clearTurnResults() {
	a.closeTurnResult()
	a.closeResultPreview()
	a.results.summaryKey, a.results.summaries = "", nil
	a.results.denied = ""
	a.results.reveal = ""
	if a.results.thumbs != nil {
		a.results.thumbs.cancel()
		a.results.thumbs = nil
	}
}

func (a *App) syncTurnResults() {
	if a.detail == nil || a.newChat != nil || a.settings != nil {
		a.clearTurnResults()
		return
	}
	if a.reviews.overview.NativeID != "" {
		a.closeTurnResult()
	}
	if p := a.results.panel; p != nil && p.key != a.detail.Session.Key {
		a.clearTurnResults()
	}
	if p := a.results.preview; p != nil && p.key != a.detail.Session.Key {
		a.closeResultPreview()
	}
	if thumbs := a.results.thumbs; thumbs != nil && thumbs.key != a.detail.Session.Key {
		thumbs.cancel()
		a.results.thumbs = nil
	}
	if a.results.summaryKey != "" && a.results.summaryKey != a.detail.Session.Key {
		a.results.summaryKey, a.results.summaries = "", nil
	}
	if a.results.denied != "" && a.results.denied != a.detail.Session.Key {
		a.results.denied = ""
	}
}

func resultVersionChanged(err error) bool {
	return err != nil && (errors.Is(err, turnreview.ErrVersion) ||
		strings.Contains(err.Error(), turnreview.ErrVersion.Error()))
}

func (a *App) closeTurnResult() {
	if p := a.results.panel; p != nil {
		p.cancel()
		a.results.panel = nil
	}
}

func (a *App) applyTurnResults(key string, updates []turnresult.Update) {
	if a.results.denied == key {
		a.results.denied = ""
	}
	if a.results.summaryKey != key {
		a.results.summaryKey, a.results.summaries = key, map[string]turnresult.Reply{}
	}
	visible := make(map[string]bool)
	if a.detail != nil && a.detail.Session.Key == key {
		for _, turn := range a.detail.Turns {
			if turn.ID != "" {
				visible[turn.ID] = true
			}
		}
	}
	for _, update := range updates {
		if !turnresult.ValidID(update.TurnID) {
			continue
		}
		if visible[update.TurnID] {
			a.results.summaries[update.TurnID] = update.Result
		}
		if p := a.results.panel; p != nil && p.key == key && p.turn == update.TurnID {
			p.summaryGen++
			p.summaryErr = ""
			p.nextSummary = time.Now().Add(4 * time.Second)
			p.applySummary(update.Result)
		}
		if p := a.results.preview; p != nil && p.key == key && p.turn == update.TurnID {
			allowed := false
			for _, asset := range update.Result.Artifacts {
				if asset.ID == p.id {
					allowed = true
					break
				}
			}
			if !allowed {
				a.closeResultPreview()
			}
		}
	}
}

func (a *App) resultEntry(c *ui.Context, turn *model.Turn, running bool) {
	if _, ok := a.src.(resultReader); !ok || a.detail == nil || !turnresult.ValidID(turn.ID) {
		return
	}
	key := a.detail.Session.Key
	label := "本轮结果"
	res := a.results.summaries[turn.ID]
	if p := a.results.panel; p != nil && p.key == key && p.turn == turn.ID {
		p.running = running
		res = p.summary
	}
	var counts []string
	if count := resultFiles(res.Review.Summary); count > 0 {
		counts = append(counts, fmt.Sprintf("%d 个文件改动", count))
	}
	if n := len(readyAssets(res.Images)); n > 0 {
		counts = append(counts, fmt.Sprintf("%d 张图片", n))
	}
	if n := len(readyAssets(res.Artifacts)); n > 0 {
		counts = append(counts, fmt.Sprintf("%d 个产物", n))
	}
	if len(counts) == 0 {
		return
	}
	label += " · " + strings.Join(counts, " · ")
	if ui.Button(c, label).AlignSelf(ui.Start).Tooltip("查看这轮的文件改动、图片和已发布产物").Clicked() {
		a.openTurnResult(key, turn.ID, running)
	}
}

func resultFiles(summary turnreview.Summary) int {
	if summary.Status != turnreview.StatusReady || summary.Version == "" {
		return 0
	}
	return summary.FileCount
}

func readyAssets(assets []turnresult.Asset) []turnresult.Asset {
	var ready []turnresult.Asset
	for _, asset := range assets {
		if asset.Status == "ready" {
			ready = append(ready, asset)
		}
	}
	return ready
}

func (a *App) openTurnResult(key, turn string, running bool) {
	a.closeTurnResult()
	ctx, cancel := context.WithCancel(context.Background())
	p := &turnResultPanel{key: key, turn: turn, running: running, ctx: ctx, cancel: cancel, drawer: true}
	if a.results.summaryKey == key {
		p.summary = a.results.summaries[turn]
	}
	a.results.panel = p
	a.loadResultSummary(p)
}

func (a *App) resultTask(ctx context.Context, run func(context.Context)) {
	task := func() {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		run(ctx)
	}
	if a.win == nil {
		task()
		return
	}
	go task()
}

func (a *App) updateResultPanel(panel *turnResultPanel, update func()) {
	a.onMain(func() {
		if a.results.panel != panel || panel.ctx.Err() != nil {
			return
		}
		update()
		if a.win != nil {
			a.win.Invalidate()
		}
	})
}

func (a *App) loadResultSummary(p *turnResultPanel) {
	src, ok := a.src.(resultReader)
	if !ok || p.summaryBusy {
		return
	}
	p.summaryBusy = true
	p.summaryErr = ""
	req := turnresult.Request{Key: p.key, TurnID: p.turn}
	gen := p.summaryGen
	a.resultTask(p.ctx, func(ctx context.Context) {
		res, err := src.TurnResult(ctx, req)
		a.updateResultPanel(p, func() {
			p.summaryBusy = false
			if gen != p.summaryGen {
				return
			}
			p.nextSummary = time.Now().Add(2 * time.Second)
			if err != nil {
				p.summaryErr = resultError(err)
				if resultPermissionDenied(err) {
					a.discardResultSession(p.key)
				}
				return
			}
			if a.results.denied == p.key {
				a.results.denied = ""
			}
			a.applyTurnResults(p.key, []turnresult.Update{{TurnID: p.turn, Result: res}})
		})
	})
}

func (p *turnResultPanel) applySummary(res turnresult.Reply) {
	old, next := p.summary.Review.Summary, res.Review.Summary
	if old.Version != next.Version || old.Status != next.Status && next.Status != "ready" {
		p.files = nil
		p.filesLoaded, p.filesBusy, p.hasMore = false, false, false
		p.filesErr, p.patchErr, p.reviewVersion = "", "", ""
		p.selected, p.patch, p.diff, p.patchBusy = turnreview.File{}, nil, nil, false
		p.nextOffset = 0
	}
	p.summary = res
}

func (a *App) loadResultFiles(p *turnResultPanel) {
	version := p.summary.Review.Summary.Version
	if p.filesBusy || version == "" {
		return
	}
	p.filesBusy = true
	p.filesErr = ""
	p.reviewVersion = version
	req := turnresult.Request{Key: p.key, TurnID: p.turn,
		Review: turnreview.Query{Version: version, Offset: p.nextOffset, Limit: 48, List: true}}
	src := a.src.(resultReader)
	a.resultTask(p.ctx, func(ctx context.Context) {
		res, err := src.TurnResult(ctx, req)
		a.updateResultPanel(p, func() {
			if p.reviewVersion != version {
				return
			}
			p.filesBusy = false
			if resultVersionChanged(err) {
				a.loadResultSummary(p)
				return
			}
			if err != nil {
				if resultPermissionDenied(err) {
					a.discardResultSession(p.key)
					p.summaryErr = resultError(err)
					return
				}
				p.filesErr = resultError(err)
				return
			}
			if res.Review.Summary.Version != version || res.Review.Summary.Status != "ready" {
				a.loadResultSummary(p)
				return
			}
			p.files = append(p.files, res.Review.Files...)
			p.filesLoaded = true
			p.hasMore = res.Review.HasMore && res.Review.NextOffset > p.nextOffset
			p.nextOffset = res.Review.NextOffset
		})
	})
}

func (a *App) loadResultPatch(p *turnResultPanel, file turnreview.File) {
	version := p.summary.Review.Summary.Version
	p.selected, p.patch, p.diff, p.patchErr = file, nil, nil, ""
	p.patchBusy = !file.Binary
	if file.Binary {
		return
	}
	req := turnresult.Request{Key: p.key, TurnID: p.turn,
		Review: turnreview.Query{Version: version, FileID: file.ID}}
	src := a.src.(resultReader)
	a.resultTask(p.ctx, func(ctx context.Context) {
		res, err := src.TurnResult(ctx, req)
		var diff *editor.DiffState
		if patch := res.Review.Patch; patch != nil && err == nil {
			diff = resultDiff(file.Path, patch.Text)
		}
		a.updateResultPanel(p, func() {
			if p.reviewVersion != version || p.selected.ID != file.ID {
				return
			}
			p.patchBusy = false
			switch {
			case resultVersionChanged(err):
				a.loadResultSummary(p)
			case err != nil && resultPermissionDenied(err):
				a.discardResultSession(p.key)
				p.summaryErr = resultError(err)
			case err != nil:
				p.patchErr = resultError(err)
			case res.Review.Summary.Version != version || res.Review.Summary.Status != "ready":
				a.loadResultSummary(p)
			case res.Review.Patch != nil && res.Review.Patch.FileID == file.ID:
				p.patch, p.diff = res.Review.Patch, diff
			default:
				p.patchErr = "此文件的补丁暂不可用"
			}
		})
	})
}

func resultDiff(path, text string) *editor.DiffState {
	files, _ := editor.ParsePatch(text)
	if len(files) != 1 || len(files[0].Hunks) == 0 {
		return nil
	}
	diff := &editor.DiffState{Layout: editor.DiffUnified, Wrap: true}
	diff.SetPatch(files[0])
	if lang := editor.LanguageFor(path); lang != nil {
		diff.Old.SetLanguage(lang)
		diff.New.SetLanguage(lang)
	}
	return diff
}

func resultError(err error) string {
	if resultPermissionDenied(err) {
		return "无权读取此结果"
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "offline") || strings.Contains(lower, "did not answer") {
		return "源机当前不可用，重新连接后可重试"
	}
	return msg
}

func resultPermissionDenied(err error) bool {
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "forbidden") || strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "无权读取")
}

func (a *App) discardResultSession(key string) {
	a.results.denied = key
	if a.results.summaryKey == key {
		a.results.summaryKey, a.results.summaries = "", nil
	}
	if p := a.results.panel; p != nil && p.key == key {
		p.summaryGen++
		p.applySummary(turnresult.Reply{})
		p.summaryErr = "无权读取此结果"
	}
	if p := a.results.preview; p != nil && p.key == key {
		a.closeResultPreview()
	}
	if thumbs := a.results.thumbs; thumbs != nil && thumbs.key == key {
		thumbs.cancel()
		a.results.thumbs = nil
	}
}

func (a *App) conversationWithResults(c *ui.Context) {
	pane := a.results.panel
	if pane == nil {
		a.conversation(c)
		return
	}
	width, height := c.Size()
	if width-a.sidebarWidth < 790 {
		a.conversation(c)
		ui.DialogBase(c, &pane.drawer, func(back, panel ui.Element) {
			back.Background(ui.RGBA(0, 0, 0, 0.28))
			panel.Column().Width(min(width-48, 600)).MaxHeight(min(height-48, 630)).
				Radius(12).Clip().Background(c.Theme().Surface)
			if pane.selected.ID != "" {
				panel.Height(min(height-48, 630))
			}
			panel.Children(func() {
				a.turnResultView(c, pane)
			})
		})
		if !pane.drawer {
			a.closeTurnResult()
		}
		return
	}
	if a.results.preview == nil && c.Shortcut(0, ui.KeyEscape) {
		a.closeTurnResult()
		a.conversation(c)
		return
	}
	ui.Row(c).Grow(1).FillWidth().MinHeight(0).AlignItems(ui.Stretch).Clip().Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).MinHeight(0).Children(func() { a.conversation(c) })
		ui.Column(c).Width(min((width-a.sidebarWidth)*0.46, 540)).Shrink(0).MinHeight(0).Clip().
			BorderStartWidth(1).BorderColor(c.Theme().Border).
			Background(c.Theme().Surface).Children(func() { a.turnResultView(c, pane) })
	})
}

func (a *App) turnResultView(c *ui.Context, p *turnResultPanel) {
	t := c.Theme()
	if a.detail != nil {
		for _, turn := range a.detail.Turns {
			if turn.ID == p.turn {
				p.running = turnRunning(turn, a.detail)
				break
			}
		}
	}
	review := p.summary.Review.Summary
	if !p.summaryBusy && !p.mutating && p.summaryErr == "" && (p.running || resultPending(p.summary)) {
		if wait := time.Until(p.nextSummary); wait <= 0 {
			a.loadResultSummary(p)
		} else {
			c.After(wait)
		}
	}
	ui.Row(c).Padding(10, 14).Gap(8).AlignItems(ui.Center).FillWidth().Shrink(0).Children(func() {
		ui.Text(c, "本轮结果").FontSize(14).Bold().SingleLine().MinWidth(0).Grow(1)
		if ui.Button(c, "× 关闭").Label("关闭本轮结果").Tooltip("关闭本轮结果（Esc）").Shrink(0).Clicked() {
			a.closeTurnResult()
		}
	})
	ui.Divider(c)
	if p.selected.ID != "" {
		a.resultPatchView(c, p)
		return
	}
	ui.Scroll(c).Grow(1).MinHeight(0).MinWidth(0).FillWidth().TrackScroll(&p.infoScroll).Children(func() {
		ui.Column(c).FillWidth().Padding(12, 14).Gap(14).Children(func() {
			if p.summaryErr != "" {
				ui.Text(c, p.summaryErr).FontSize(11).TextColor(t.Warning).FillWidth()
				if ui.Button(c, "重试").AlignSelf(ui.Start).Disabled(p.summaryBusy || p.mutating).Clicked() {
					a.loadResultSummary(p)
				}
			}
			if p.summaryBusy && review.Status == "" {
				ui.Spinner(c).Size(15, 15).Label("正在读取本轮结果")
				return
			}
			if resultFiles(review) > 0 {
				a.resultReviewSection(c, p, review)
			}
			a.resultAssetsView(c, p)
			if p.summaryErr == "" && !p.summaryBusy && resultFiles(review) == 0 &&
				len(readyAssets(p.summary.Images))+len(readyAssets(p.summary.Artifacts)) == 0 {
				ui.Text(c, "本轮暂无可查看的结果").FontSize(11).TextColor(t.TextMuted)
			}
		})
	})
}

func resultPending(res turnresult.Reply) bool {
	if res.Review.Summary.Status == "pending" {
		return true
	}
	for _, image := range res.Images {
		if image.Status == "pending" {
			return true
		}
	}
	return false
}

func (a *App) resultReviewSection(c *ui.Context, p *turnResultPanel, summary turnreview.Summary) {
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(6).Children(func() {
		title := "文件改动"
		if summary.Scope == "workspace" {
			title = "轮次期间工作区差异"
		}
		ui.Text(c, title).FontSize(13).Bold()
		ui.Text(c, fmt.Sprintf("%d 个文件 · +%d / −%d", summary.FileCount, summary.Added, summary.Deleted)).
			FontSize(11).TextColor(t.TextMuted)
		for _, file := range p.files {
			name := file.Path
			if file.OldPath != "" && file.OldPath != file.Path {
				name = file.OldPath + " → " + file.Path
			}
			ui.Row(c).Gap(6).AlignItems(ui.Center).FillWidth().Children(func() {
				btn := ui.Button(c, name).Grow(1).SingleLine().Tooltip(name)
				if btn.Clicked() {
					a.loadResultPatch(p, file)
				}
				if file.Binary {
					ui.Text(c, "二进制").FontSize(10).TextColor(t.TextMuted)
				} else {
					ui.Text(c, fmt.Sprintf("+%d", file.Added)).FontSize(10).TextColor(t.Success)
					ui.Text(c, fmt.Sprintf("−%d", file.Deleted)).FontSize(10).TextColor(t.Danger)
				}
			})
		}
		if p.filesErr != "" {
			ui.Text(c, p.filesErr).FontSize(11).TextColor(t.Warning)
		}
		if p.filesBusy {
			ui.Text(c, "正在读取文件清单…").FontSize(11).TextColor(t.TextMuted)
		} else if !p.filesLoaded || p.hasMore {
			label := "查看改动"
			if p.filesLoaded {
				label = "加载更多文件"
			}
			if ui.Button(c, label).AlignSelf(ui.Start).Clicked() {
				a.loadResultFiles(p)
			}
		}

		if reason := resultReviewReason(summary); reason != "" {
			ui.Text(c, reason).FontSize(10.5).TextColor(t.TextMuted).FillWidth()
		}
	})
}

func resultReviewReason(summary turnreview.Summary) string {
	switch summary.Reason {
	case "no_baseline":
		return "执行前没有保存工作区基线，无法补算历史改动。"
	case "not_git_worktree":
		return "本轮运行目录不在 Git 工作区。"
	case "snapshot_missing":
		return "对应的 Git 快照已不可读取。"
	case "overlapping_turns":
		return "工作区有重叠执行，差异可能包含其他轮次的改动。"
	case "git_history_changed":
		return "执行期间 Git 历史发生变化。"
	case "interrupted_boundary":
		return "执行中断，无法确认工作区的起止快照。"
	case "worktree_limit":
		return "工作区超出检查点的采集限制。"
	}
	if summary.Partial {
		return "部分文件未纳入快照。"
	}
	return ""
}

func (a *App) resultPatchView(c *ui.Context, p *turnResultPanel) {
	t := c.Theme()
	ui.Row(c).Padding(8, 12).Gap(6).AlignItems(ui.Center).Children(func() {
		if ui.Button(c, "返回文件清单").Clicked() {
			p.selected = turnreview.File{}
		}
		ui.Text(c, p.selected.Path).FontSize(11.5).SingleLine().Grow(1).
			Tooltip(p.selected.Path)
	})
	switch {
	case p.selected.Binary:
		ui.Text(c, "二进制文件没有文本补丁").Padding(8, 12).FontSize(11).TextColor(t.TextMuted)
	case p.patchBusy:
		ui.Text(c, "正在读取补丁…").Padding(8, 12).FontSize(11).TextColor(t.TextMuted)
	case p.patchErr != "":
		ui.Text(c, p.patchErr).Padding(8, 12).FontSize(11).TextColor(t.Warning)
		if ui.Button(c, "重试读取补丁").AlignSelf(ui.Start).Clicked() {
			a.loadResultPatch(p, p.selected)
		}
	case p.patch != nil:
		if p.patch.Truncated {
			ui.Text(c, "补丁已截断").Padding(0, 12, 8, 12).FontSize(11).TextColor(t.Warning)
		}
		switch {
		case p.diff != nil:
			editor.DiffView(c, p.diff).FillWidth().Grow(1).MinHeight(0).Clip()
		case p.patch.Text == "":
			ui.Text(c, "没有文本行变更").Padding(8, 12).FontSize(11).TextColor(t.TextMuted)
		default:
			ui.Scroll(c).Grow(1).FillWidth().Children(func() { a.code(c, p.patch.Text) })
		}
	}
}
