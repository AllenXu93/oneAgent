package view

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnreview"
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
	key, turn     string
	attached      string
	worktree      *turnreview.WorktreeReview
	running       bool
	ctx           context.Context
	cancel        context.CancelFunc
	listPercent   float32
	listCollapsed bool
	expanded      bool

	summary     turnresult.Reply
	summaryBusy bool
	summaryErr  string
	summaryGen  uint64
	nextSummary time.Time
	infoScroll  ui.ScrollState
	chatAligned bool

	files         []turnreview.File
	filesLoaded   bool
	filesBusy     bool
	filesErr      string
	nextOffset    int
	hasMore       bool
	selected      *turnreview.File
	revealFile    string
	patch         *turnreview.Patch
	diff          *editor.DiffState
	patchBusy     bool
	patchErr      string
	reviewVersion string
	publishing    bool
	assetErr      string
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
		if p := a.toolbox.preview; p != nil && p.key == key && p.turn == update.TurnID {
			p.summaryGen++
			p.summaryErr = ""
			p.nextSummary = time.Now().Add(4 * time.Second)
			p.applySummary(update.Result)
		}
		if p := a.results.preview; p != nil && p.key == key && p.turn == update.TurnID {
			assets := update.Result.Artifacts
			if len(p.gallery) > 0 {
				assets = update.Result.Images
			}
			if !slices.ContainsFunc(assets, func(asset turnresult.Asset) bool {
				return asset.ID == p.id && (p.version == "" || p.version == asset.Version)
			}) {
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
	res := a.results.summaries[turn.ID]
	if p := a.results.panel; p != nil && p.key == key && p.turn == turn.ID {
		p.running = running
		res = p.summary
	}
	var counts []string
	review := res.Review.Summary
	if count := resultFiles(review); count > 0 {
		if review.Reason == turnreview.ReasonCommitFallback {
			counts = append(counts, fmt.Sprintf("提交差异 · %d 个文件", count))
		} else {
			counts = append(counts, fmt.Sprintf("%d 个文件改动", count))
		}
	} else if !running && resultDiffUnavailable(review) {
		counts = append(counts, "改动详情不可用")
	}
	if n := len(readyAssets(res.Images)); n > 0 {
		counts = append(counts, fmt.Sprintf("%d 张图片", n))
	}
	if n := len(readyAssets(res.Artifacts)); n > 0 {
		counts = append(counts, fmt.Sprintf("%d 个产物", n))
	}
	pending := resultPending(res)
	if len(counts) == 0 {
		// A turn still running has nothing to open yet; its entry appears when
		// the result lands instead of advertising an empty panel. A settled
		// turn keeps the preparing entry, so it does not blink in and out
		// while the files are prepared.
		if running || !pending {
			return
		}
		counts = append(counts, "准备中…")
	}
	detail := strings.Join(counts, " · ")
	label := "查看本轮结果，" + detail
	if resultAction(c, resultsMark, label, detail, false).AlignSelf(ui.Start).Tooltip(label).Clicked() {
		a.openTurnResult(key, turn.ID, running)
	}
}

func resultFiles(summary turnreview.Summary) int {
	if summary.Status != turnreview.StatusReady || summary.Version == "" {
		return 0
	}
	return summary.FileCount
}

func resultDiffUnavailable(summary turnreview.Summary) bool {
	return summary.Status == turnreview.StatusUnavailable &&
		(summary.Reason == turnreview.ReasonWorktreeLimit || summary.Reason == turnreview.ReasonPartialCoverage)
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

func (p *turnResultPanel) reviewCopy() *turnResultPanel {
	// The popover and the right pane have independent selection,
	// scroll and cancellation lifetimes, even on the same review.
	ctx, cancel := context.WithCancel(context.Background())
	return &turnResultPanel{key: p.key, turn: p.turn, attached: p.attached, worktree: p.worktree,
		running: p.running, ctx: ctx, cancel: cancel, summary: p.summary,
		files: slices.Clone(p.files), filesLoaded: p.filesLoaded, hasMore: p.hasMore,
		nextOffset: p.nextOffset, reviewVersion: p.reviewVersion}
}

func (a *App) openTurnResult(key, turn string, running bool) {
	if a.btw != nil {
		a.btw.collapsed = true
	}
	a.closeTurnResult()
	if p := a.toolbox.preview; p != nil && p.key == key && p.turn == turn && (p.filesLoaded || resultDiffUnavailable(p.summary.Review.Summary)) && p.filesErr == "" && p.summaryErr == "" && !p.summaryBusy && !running {
		a.results.panel = p.reviewCopy()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &turnResultPanel{key: key, turn: turn, running: running, ctx: ctx, cancel: cancel}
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
		if (a.results.panel != panel && a.toolbox.preview != panel) || panel.ctx.Err() != nil {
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
		p.selected, p.patch, p.diff, p.patchBusy = nil, nil, nil, false
		p.nextOffset, p.revealFile = 0, ""
	}
	p.summary = res
}

func (a *App) loadResultFiles(p *turnResultPanel, advanceFrom *turnreview.File) {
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
			if advanceFrom != nil && p.selected == advanceFrom && len(res.Review.Files) > 0 {
				a.loadResultPatch(p, res.Review.Files[0])
			}
		})
	})
}

func (a *App) loadResultPatch(p *turnResultPanel, file turnreview.File) {
	version := p.summary.Review.Summary.Version
	p.selected, p.patch, p.diff, p.patchErr = &file, nil, nil, ""
	p.revealFile = file.ID
	p.patchBusy = !file.Binary
	if file.Binary {
		return
	}
	if w := p.worktree; w != nil {
		a.resultTask(p.ctx, func(ctx context.Context) {
			patch, err := w.Patch(ctx, file.ID)
			var diff *editor.DiffState
			if err == nil {
				diff = resultDiff(file.Path, patch.Text)
			}
			a.updateResultPanel(p, func() {
				if p.selected != &file {
					return
				}
				p.patchBusy = false
				if err != nil {
					p.patchErr = "工作树文件已更改或无法读取，请重新打开文件列表"
					return
				}
				p.patch, p.diff = patch, diff
			})
		})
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
			if p.reviewVersion != version || p.selected != &file {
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
	if p := a.toolbox.preview; p != nil && p.key == key {
		a.toolbox.clearPreview()
	}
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

func (a *App) resultReviewOpen() bool {
	p := a.results.panel
	return p != nil && a.detail != nil && p.key == a.detail.Session.Key && a.settings == nil &&
		a.newChat == nil && a.reviews.overview.NativeID == "" && resultFiles(p.summary.Review.Summary) > 0
}

const (
	diffListMin  float32 = 160
	diffPatchMin float32 = 252
)

func (a *App) resultReviewWorkspace(c *ui.Context, p *turnResultPanel) {
	t := c.Theme()
	a.refreshTurnResult(c, p)
	if !p.summaryBusy && !p.filesLoaded && !p.filesBusy && p.filesErr == "" {
		a.loadResultFiles(p, nil)
	}
	ui.Row(c).FillWidth().Padding(6, 9).Gap(7).AlignItems(ui.Center).Children(func() {
		if p.selected != nil && a.headerGlyph(c, sidebarMark, "展开或收起改动列表", t.TextMuted, !p.listCollapsed).Tooltip("展开或收起改动列表").Clicked() {
			p.listCollapsed = !p.listCollapsed
		}
		ui.Text(c, "Diff").FontSize(13).Bold()
		label := a.resultTurnContext(p)
		ui.Text(c, label).SingleLine().TruncateMiddle().MinWidth(0).Grow(1).FontSize(11).TextColor(t.TextMuted).Tooltip(label)
		if s := p.summary.Review.Summary; p.selected != nil && (s.Added > 0 || s.Deleted > 0) {
			ui.Text(c, fmt.Sprintf("+%d", s.Added)).FontSize(11).TextColor(t.Success)
			ui.Text(c, fmt.Sprintf("−%d", s.Deleted)).FontSize(11).TextColor(t.Danger)
		}
		inspectorExpandButton(c, &p.expanded)
		if fileButton(c, "×", "关闭 Diff").Tooltip("关闭 Diff（Esc）").Clicked() || a.resultEscape(c) {
			a.closeTurnResult()
			c.AnimationFrame()
		}
	})
	if a.results.panel != p {
		return
	}
	ui.Divider(c)
	if p.selected == nil {
		a.turnResultContents(c, p)
		return
	}
	if p.listCollapsed {
		a.resultPatchView(c, p)
		return
	}
	const listPercent = 36
	if p.listPercent == 0 {
		p.listPercent = listPercent
	}
	width := a.sessionPanesTotalWidth(c)
	if !p.expanded {
		width = (width - 1) * (1 - a.previewSplit(width)/100)
	}
	usable := max(width-1, 1)
	split := clampFloat32(p.listPercent, diffListMin*100/usable, 100-diffPatchMin*100/usable)
	before := split
	ui.SplitPercent(c, &split, func() {
		ui.Column(c).Fill().MinWidth(0).Clip().Children(func() { a.turnResultContents(c, p) })
	}, func() {
		ui.Column(c).Fill().MinWidth(0).Clip().Children(func() { a.resultPatchView(c, p) })
	}).SplitReset(listPercent).FillWidth().Grow(1).MinHeight(0)
	if split != before {
		p.listPercent = split
	}
}

func (a *App) resultEscape(c *ui.Context) bool {
	return a.board == nil && !a.toolbox.open && a.results.preview == nil && c.Shortcut(0, ui.KeyEscape)
}

func (a *App) refreshTurnResult(c *ui.Context, p *turnResultPanel) {
	if p.worktree != nil {
		return
	}
	if a.detail != nil {
		for _, turn := range a.detail.Turns {
			if turn.ID == p.turn {
				p.running = a.turnRunning(turn, a.detail)
				break
			}
		}
	}
	if !p.summaryBusy && !p.publishing && p.summaryErr == "" && (p.running || resultPending(p.summary)) {
		if wait := time.Until(p.nextSummary); wait <= 0 {
			a.loadResultSummary(p)
		} else {
			c.After(wait)
		}
	}
}

func (a *App) turnResultView(c *ui.Context, p *turnResultPanel) {
	t := c.Theme()
	a.refreshTurnResult(c, p)
	ui.Row(c).Padding(10, 14).Gap(8).AlignItems(ui.Center).FillWidth().Shrink(0).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			ui.Text(c, "本轮结果").FontSize(14).Bold().SingleLine()
			if context := a.resultTurnContext(p); context != "" {
				ui.Text(c, context).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
			}
		})
		if iconAction(c, backMark, "回到回复", "关闭结果并在对话中定位这一轮").Shrink(0).Clicked() {
			a.backToResultTurn(p)
		}
		if iconAction(c, xMark, "关闭本轮结果", "关闭本轮结果（Esc）").Shrink(0).Clicked() || a.resultEscape(c) {
			a.closeTurnResult()
		}
	})
	ui.Divider(c)
	a.turnResultContents(c, p)
}

func (a *App) turnResultContents(c *ui.Context, p *turnResultPanel) {
	t := c.Theme()
	review := p.summary.Review.Summary
	if resultFiles(review) > 0 {
		ui.Row(c).FillWidth().Height(42).Padding(4, 10, 4, 12).Gap(4).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				title := "文件改动"
				if p.worktree != nil {
					title = "未提交改动"
				}
				if review.Reason == turnreview.ReasonCommitFallback {
					title = "轮次期间的提交差异"
				} else if review.Scope == turnreview.ScopeWorkspace {
					title = "轮次期间工作区差异"
				}
				ui.Text(c, title).FontSize(12).Bold().SingleLine().Tooltip(title)
				summary := fmt.Sprintf("%d 个文件 · +%d / −%d", review.FileCount, review.Added, review.Deleted)
				caption := summary
				if p.selected != nil {
					caption = fmt.Sprintf("%d 个文件", review.FileCount)
				}
				ui.Text(c, caption).FontSize(11).TextColor(t.TextMuted).SingleLine().Tooltip(summary)
			})
			if p.worktree == nil {
				a.resultPublishAction(c, p)
			}
		})
		ui.Divider(c)
	}
	ui.Scroll(c).Grow(1).MinHeight(0).MinWidth(0).FillWidth().TrackScroll(&p.infoScroll).Children(func() {
		ui.Column(c).FillWidth().Padding(8, 5).Gap(12).Children(func() {
			if p.summaryErr != "" {
				ui.Text(c, p.summaryErr).FontSize(11).TextColor(t.Warning).FillWidth()
				if ui.Button(c, "重试").AlignSelf(ui.Start).Disabled(p.summaryBusy).Clicked() {
					a.loadResultSummary(p)
				}
			}
			if p.summaryBusy && review.Status == "" {
				ui.Spinner(c).Size(15, 15).Label("正在读取本轮结果")
				return
			}
			if resultFiles(review) > 0 {
				a.resultReviewSection(c, p, review)
			} else if resultDiffUnavailable(review) {
				ui.Text(c, resultReviewReason(review)).FontSize(11).TextColor(t.TextMuted).FillWidth()
			}
			a.resultAssetsView(c, p)
			if p.assetErr != "" {
				ui.Text(c, p.assetErr).FontSize(11).TextColor(t.Warning).FillWidth()
			}
			if p.summaryErr == "" && !p.summaryBusy && resultFiles(review) == 0 && !resultDiffUnavailable(review) &&
				len(readyAssets(p.summary.Images))+len(readyAssets(p.summary.Artifacts)) == 0 {
				if resultPending(p.summary) {
					ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
						ui.Spinner(c).Size(12, 12)
						ui.Text(c, "结果正在准备…").FontSize(11).TextColor(t.TextMuted)
					})
				} else {
					ui.Text(c, "本轮暂无可查看的结果").FontSize(11).TextColor(t.TextMuted)
				}
			}
		})
	})
}

func resultPending(res turnresult.Reply) bool {
	if res.Review.Summary.Status == "pending" {
		return true
	}
	for _, assets := range [][]turnresult.Asset{res.Images, res.Artifacts} {
		for _, asset := range assets {
			if asset.Status == "pending" {
				return true
			}
		}
	}
	return false
}

func (a *App) resultReviewSection(c *ui.Context, p *turnResultPanel, summary turnreview.Summary) {
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(6).Children(func() {
		ui.Column(c).FillWidth().Gap(2).Children(func() {
			files := p.files
			preview := a.toolbox.preview == p
			const firstPage = 4
			if preview && !a.toolbox.expanded[boxFiles]["全部改动"] && len(files) > firstPage {
				files = files[:firstPage]
			}
			for _, file := range files {
				c.Key(file.ID)
				a.resultFileRow(c, p, file)
			}
			if preview && len(p.files) > firstPage {
				icon, label := chevronDownMark, fmt.Sprintf("展开其余 %d 个文件", len(p.files)-firstPage)
				if len(files) > firstPage {
					icon, label = chevronUpMark, "收起文件列表"
				}
				if resultAction(c, icon, "展开或收起改动文件", label, false).AlignSelf(ui.Start).Clicked() {
					a.toolbox.toggleSection("全部改动")
				}
			}
		})
		if p.filesErr != "" {
			ui.Text(c, p.filesErr).FontSize(11).TextColor(t.Warning)
			if ui.Button(c, "重试读取文件清单").AlignSelf(ui.Start).Clicked() {
				a.loadResultFiles(p, nil)
			}
		}
		if p.filesBusy {
			ui.Text(c, "正在读取文件清单…").FontSize(11).TextColor(t.TextMuted)
		} else if p.filesLoaded && p.hasMore {
			if resultAction(c, chevronDownMark, "加载更多文件", "更多文件", false).AlignSelf(ui.Start).Clicked() {
				a.loadResultFiles(p, nil)
			}
		}

		if reason := resultReviewReason(summary); reason != "" {
			ui.Text(c, reason).FontSize(10.5).TextColor(t.TextMuted).FillWidth()
		}
	})
}

func resultAction(c *ui.Context, icon *ui.SVG, label, text string, disabled bool) ui.Element {
	t := c.Theme()
	button := ui.ButtonBase(c).Height(28).MinWidth(0).MaxWidthPercent(100).Clip().
		Padding(0, 6).Gap(5).Radius(6).Label(label).Disabled(disabled)
	color := tint(t.Text, 0.76)
	if disabled {
		color = t.TextMuted
	} else if button.Hovered() {
		button.Background(t.SurfaceHover)
		color = t.Text
	}
	button.Children(func() {
		ui.Icon(c, icon).Size(16, 16).Shrink(0).TextColor(color)
		if text != "" {
			ui.Text(c, text).FontSize(12).TextColor(color).SingleLine().MinWidth(0).Shrink(1)
		}
	})
	return button
}

func (a *App) resultFileRow(c *ui.Context, p *turnResultPanel, file turnreview.File) {
	t := c.Theme()
	name := filepath.Base(file.Path)
	if file.OldPath != "" && file.OldPath != file.Path {
		name = filepath.Base(file.OldPath) + " → " + name
	}
	dir := filepath.Dir(file.Path)
	if dir == "." {
		dir = ""
	}
	badge, color := resultFileBadge(t, file.Status)
	selected := p.selected != nil && p.selected.ID == file.ID
	row := ui.ButtonBase(c).FillWidth().MinWidth(0).Clip().Padding(5, 7).Radius(5).Gap(7).
		AlignItems(ui.Center).Label(file.Path).Tooltip(file.Path).Selected(selected)
	if selected {
		row.Background(t.Selection).TextColor(t.Text)
	} else if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Text(c, badge).FontSize(9.5).FontWeight(700).TextColor(color).Width(13)
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			ui.Text(c, name).FontSize(12).SingleLine().TruncateMiddle().FillWidth()
			if hint := resultFileHint(file, dir); hint != "" {
				ui.Text(c, hint).FontSize(10).TextColor(t.TextMuted).SingleLine().TruncateMiddle().FillWidth()
			}
		})
		if p.selected != nil && a.results.panel == p {
			return
		}
		if file.Binary {
			ui.Text(c, "二进制").FontSize(10).TextColor(t.TextMuted)
		} else {
			if file.Added > 0 {
				ui.Text(c, fmt.Sprintf("+%d", file.Added)).FontSize(10).TextColor(t.Success)
			}
			if file.Deleted > 0 {
				ui.Text(c, fmt.Sprintf("−%d", file.Deleted)).FontSize(10).TextColor(t.Danger)
			}
		}
	})
	if p.revealFile == file.ID {
		row.ScrollIntoView()
		p.revealFile = ""
	}
	if !selected && row.Clicked() {
		if a.toolbox.preview == p {
			a.closeTurnResult()
			p = p.reviewCopy()
			p.chatAligned = true
			a.results.panel = p
		}
		a.loadResultPatch(p, file)
	}
}

func resultFileBadge(t *ui.Theme, status string) (string, ui.Color) {
	letter, color := "M", t.TextMuted
	if status != "" {
		letter = strings.ToUpper(status[:1])
		switch letter {
		case "A":
			color = t.Success
		case "D":
			color = t.Danger
		case "R", "C":
			color = t.Accent
		case "T":
			color = t.Warning
		}
	}
	return letter, color
}

func resultFileHint(file turnreview.File, dir string) string {
	var parts []string
	if dir != "" {
		parts = append(parts, dir)
	}
	if file.OldPath != "" && file.OldPath != file.Path {
		parts = append(parts, "原 "+file.OldPath)
	}
	return strings.Join(parts, " · ")
}

func (a *App) resultTurnContext(p *turnResultPanel) string {
	if p.worktree != nil {
		return p.worktree.Branch
	}
	if a.detail == nil {
		return ""
	}
	for _, turn := range a.detail.Turns {
		if turn.ID != p.turn {
			continue
		}
		label := fmt.Sprintf("第 %d 轮", turn.Index+1)
		when := turn.Started
		if when.IsZero() {
			for _, block := range turn.Blocks {
				if !block.Time.IsZero() {
					when = block.Time
					break
				}
			}
		}
		if !when.IsZero() {
			label += " · " + when.Format("15:04")
		}
		return label
	}
	return ""
}

func (a *App) backToResultTurn(p *turnResultPanel) {
	a.closeTurnResult()
	a.scrollToResultTurn(p.turn)
}

func (a *App) scrollToResultTurn(id string) {
	if a.detail == nil {
		return
	}
	for i, turn := range a.detail.Turns {
		if turn.ID == id {
			a.chat.FollowEnd, a.scrollToLast = false, false
			a.chat.ScrollTo(i, ui.Start)
			break
		}
	}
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
	case turnreview.ReasonCommitFallback:
		return "工作区快照采集不完整。这里仅显示轮次期间已提交的改动。"
	case turnreview.ReasonWorktreeLimit:
		return "工作区超过快照采集上限，未能确认可查看的 Git 提交。"
	case turnreview.ReasonPartialCoverage:
		return "工作区快照采集不完整，未能确认可查看的 Git 提交。"
	}
	if summary.Partial {
		return "部分文件未纳入快照。"
	}
	return ""
}

func (a *App) resultPatchView(c *ui.Context, p *turnResultPanel) {
	t := c.Theme()
	selected := p.selected
	index := slices.IndexFunc(p.files, func(file turnreview.File) bool { return file.ID == selected.ID })
	hasNext := index >= 0 && index+1 < len(p.files)
	needsPage := index >= 0 && !hasNext && p.hasMore
	ui.Row(c).Height(42).Padding(4, 12).Gap(6).FillWidth().AlignItems(ui.Center).Children(func() {
		ui.Text(c, selected.Path).FontSize(12).FontWeight(600).SingleLine().TruncateMiddle().MinWidth(0).Grow(1).
			Tooltip(selected.Path)
		if ui.Button(c, "‹").Padding(0).Size(24, 24).Label("上一个文件").Tooltip("上一个文件").Disabled(index <= 0).Clicked() {
			a.loadResultPatch(p, p.files[index-1])
		}
		if ui.Button(c, "›").Padding(0).Size(24, 24).Label("下一个文件").Tooltip("下一个文件").Disabled(!hasNext && (!needsPage || p.filesBusy)).Clicked() {
			if hasNext {
				a.loadResultPatch(p, p.files[index+1])
			} else {
				a.loadResultFiles(p, selected)
			}
		}
		if needsPage && p.filesBusy {
			ui.Spinner(c).Size(12, 12).Label("正在读取下一页文件")
		}
	})
	ui.Divider(c)
	if p.selected != selected {
		return
	}
	if needsPage && p.filesErr != "" {
		ui.Text(c, p.filesErr).Padding(0, 12, 6, 12).FontSize(11).TextColor(t.Warning)
	}
	switch {
	case selected.Binary:
		ui.Text(c, "二进制文件没有文本补丁").Padding(8, 12).FontSize(11).TextColor(t.TextMuted)
	case p.patchBusy:
		ui.Text(c, "正在读取补丁…").Padding(8, 12).FontSize(11).TextColor(t.TextMuted)
	case p.patchErr != "":
		ui.Text(c, p.patchErr).Padding(8, 12).FontSize(11).TextColor(t.Warning)
		if ui.Button(c, "重试读取补丁").AlignSelf(ui.Start).Clicked() {
			a.loadResultPatch(p, *selected)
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
