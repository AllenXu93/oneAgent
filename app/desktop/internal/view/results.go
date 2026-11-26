package view

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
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
	t := c.Theme()
	row := ui.ButtonBase(c).AlignSelf(ui.Start).MaxWidthPercent(100).Clip().
		Padding(5, 9).Radius(7).Gap(7).AlignItems(ui.Center).
		BorderWidth(1).BorderColor(t.Border).Background(t.Surface).
		Label("查看本轮结果，" + detail).
		Tooltip("查看这轮的文件改动、图片和已发布产物")
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, resultsMark).Size(13, 13).TextColor(t.TextMuted)
		ui.Text(c, "本轮结果").FontSize(12).FontWeight(600).SingleLine()
		ui.Text(c, detail).FontSize(11).TextColor(t.TextMuted).SingleLine()
	})
	if row.Clicked() {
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
				p.running = a.turnRunning(turn, a.detail)
				break
			}
		}
	}
	review := p.summary.Review.Summary
	if !p.summaryBusy && p.summaryErr == "" && (p.running || resultPending(p.summary)) {
		if wait := time.Until(p.nextSummary); wait <= 0 {
			a.loadResultSummary(p)
		} else {
			c.After(wait)
		}
	}
	// The first page of files is what the panel is for; load it with the
	// summary instead of making the user press an extra button.
	if !p.summaryBusy && !p.filesLoaded && !p.filesBusy && p.filesErr == "" && resultFiles(review) > 0 {
		a.loadResultFiles(p)
	}
	ui.Row(c).Padding(10, 14).Gap(8).AlignItems(ui.Center).FillWidth().Shrink(0).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			ui.Text(c, "本轮结果").FontSize(14).Bold().SingleLine()
			if context := a.resultTurnContext(p); context != "" {
				ui.Text(c, context).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
			}
		})
		if ui.Button(c, "回到回复").Label("回到回复").Tooltip("关闭结果并在对话中定位这一轮").Shrink(0).Clicked() {
			a.backToResultTurn(p)
		}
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
			}
			a.resultAssetsView(c, p)
			if p.summaryErr == "" && !p.summaryBusy && resultFiles(review) == 0 &&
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
		title := "文件改动"
		if summary.Scope == "workspace" {
			title = "轮次期间工作区差异"
		}
		ui.Text(c, title).FontSize(13).Bold()
		ui.Text(c, fmt.Sprintf("%d 个文件 · +%d / −%d", summary.FileCount, summary.Added, summary.Deleted)).
			FontSize(11).TextColor(t.TextMuted)
		for _, file := range p.files {
			a.resultFileRow(c, p, file)
		}
		if p.filesErr != "" {
			ui.Text(c, p.filesErr).FontSize(11).TextColor(t.Warning)
			if ui.Button(c, "重试读取文件清单").AlignSelf(ui.Start).Clicked() {
				p.filesErr = ""
				a.loadResultFiles(p)
			}
		}
		if p.filesBusy {
			ui.Text(c, "正在读取文件清单…").FontSize(11).TextColor(t.TextMuted)
		} else if p.filesLoaded && p.hasMore {
			if ui.Button(c, "加载更多文件").AlignSelf(ui.Start).Clicked() {
				a.loadResultFiles(p)
			}
		}

		if reason := resultReviewReason(summary); reason != "" {
			ui.Text(c, reason).FontSize(10.5).TextColor(t.TextMuted).FillWidth()
		}
	})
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
	row := ui.ButtonBase(c).FillWidth().Clip().Padding(5, 7).Radius(5).Gap(7).
		AlignItems(ui.Center).Tooltip(file.Path)
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Text(c, badge).FontSize(9.5).FontWeight(700).TextColor(color).Width(13)
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			ui.Text(c, name).FontSize(12).SingleLine()
			if hint := resultFileHint(file, dir); hint != "" {
				ui.Text(c, hint).FontSize(10).TextColor(t.TextMuted).SingleLine()
			}
		})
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
		ui.Icon(c, chevronRightMark).Size(10, 10).TextColor(t.TextMuted)
	})
	if row.Clicked() {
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
	row := -1
	if a.detail != nil {
		for i, turn := range a.detail.Turns {
			if turn.ID == p.turn {
				row = i
				break
			}
		}
	}
	a.closeTurnResult()
	if row >= 0 {
		a.chat.FollowEnd, a.scrollToLast = false, false
		a.chat.ScrollTo(row, ui.Start)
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
