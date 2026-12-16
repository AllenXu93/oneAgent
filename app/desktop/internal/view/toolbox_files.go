package view

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/turnresult"
	"github.com/AllenXu93/oneAgent/turnreview"
	"github.com/egoist/mygo/ui"
)

func (b *sessionToolbox) latestTurn(a *App) *model.Turn {
	turns := a.detail.Turns
	if _, ok := a.src.(resultReader); !ok || len(turns) == 0 || a.results.denied == a.detail.Session.Key {
		return nil
	}
	last := turns[len(turns)-1]
	if !turnresult.ValidID(last.ID) {
		return nil
	}
	return last
}

// Prepare only the current turn. A live feed can replace a pending summary
// while the toolbox is closed. Patches are fetched only after a selection.
func (a *App) prepareChanges(c *ui.Context, force bool) {
	b, d := &a.toolbox, a.detail
	s := d.Session
	if a.results.denied == s.Key || s.Key != a.selected {
		b.clearPreview()
		return
	}
	if s.Remote && (!b.open || b.tab != boxFiles) {
		return
	}
	var last *model.Turn
	if len(d.Turns) > 0 {
		last = d.Turns[len(d.Turns)-1]
	}
	id := turnStableKey(last)
	running := s.Status == "in_progress"
	finished := b.changeRunning && !running
	changed := b.changeTurn != id
	b.changeTurn, b.changeRunning = id, running
	turn := b.latestTurn(a)
	var res turnresult.Reply
	var known bool
	if turn != nil && a.results.summaryKey == s.Key {
		res, known = a.results.summaries[turn.ID]
	}
	if !s.Remote && filepath.IsAbs(localWorkingDir(s.CWD)) && (turn == nil || known && res.Review.Summary.Reason == "no_baseline") {
		a.prepareWorktree(force || changed || finished || (b.open && !b.wasOpen && b.openedBefore && b.preview != nil && !b.preview.summaryBusy))
		return
	}
	if turn == nil {
		b.clearPreview()
		return
	}
	p := b.preview
	if p == nil || p.turn != turn.ID || force || finished && p.summaryBusy {
		b.clearPreview()
		ctx, cancel := context.WithCancel(context.Background())
		p = &turnResultPanel{key: s.Key, turn: turn.ID, ctx: ctx, cancel: cancel, running: running}
		b.preview = p
		if known {
			p.applySummary(res)
			p.nextSummary = time.Now().Add(2 * time.Second)
		}
		if force || finished || !known {
			a.loadResultSummary(p)
		}
	} else if finished {
		a.loadResultSummary(p)
	}
	if !p.summaryBusy && p.summaryErr == "" && resultFiles(p.summary.Review.Summary) > 0 && !p.filesLoaded && !p.filesBusy && p.filesErr == "" {
		a.loadResultFiles(p, nil)
	}
	// While hidden rely on the feed for live updates. A pending review can
	// settle after the last message, so recheck it until its status changes.
	if (!b.open || b.tab != boxFiles) && !running && p.summary.Review.Summary.Status == turnreview.StatusPending && !p.summaryBusy && p.summaryErr == "" {
		if delay := time.Until(p.nextSummary); delay > 0 {
			c.After(delay)
		} else {
			a.loadResultSummary(p)
		}
	}
}

// A local Git comparison never becomes a historical turn result.
func (a *App) prepareWorktree(force bool) {
	b, s := &a.toolbox, a.detail.Session
	attached := ""
	if n := b.native; n != nil {
		if n.next.IsZero() {
			return
		}
		attached = n.attached
	}
	old := b.preview
	same := old != nil && old.turn == worktreePanel && old.attached == attached
	if same && !force {
		return
	}
	b.clearPreview()
	ctx, cancel := context.WithCancel(context.Background())
	p := &turnResultPanel{key: s.Key, turn: worktreePanel, attached: attached, ctx: ctx, cancel: cancel, chatAligned: true, summaryBusy: true}
	if same && old.worktree != nil {
		p.worktree, p.summary, p.files, p.filesLoaded = old.worktree, old.summary, old.files, old.filesLoaded
	}
	b.preview = p
	a.resultTask(p.ctx, func(ctx context.Context) {
		w, err := turnreview.ReadWorktree(ctx, localWorkingDir(s.CWD), attached)
		a.updateResultPanel(p, func() {
			p.summaryBusy = false
			if err != nil {
				p.summaryErr = "无法读取当前 Git 工作树"
				return
			}
			if w == nil {
				p.worktree, p.files, p.filesLoaded = nil, nil, false
				p.summary = turnresult.Reply{}
				return
			}
			p.worktree = w
			p.summary.Review.Summary = w.Summary
			p.files, p.filesLoaded = w.Files, true
		})
	})
}

const worktreePanel = "worktree"

// Both sections start open. Their folded state belongs to this session.
func fileGroup(c *ui.Context, folded *bool, label, title string, added, deleted int) bool {
	t := c.Theme()
	row := ui.ButtonBase(c).Label(label).FillWidth().Padding(6, 7).Gap(6).Radius(6).AlignItems(ui.Center)
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		arrow := chevronDownMark
		if *folded {
			arrow = chevronRightMark
		}
		ui.Icon(c, arrow).Size(12, 12).TextColor(t.TextMuted)
		ui.Text(c, title).FontSize(11.5).FontWeight(600).TextColor(t.Text).Grow(1)
		if added != 0 || deleted != 0 {
			ui.Text(c, fmt.Sprintf("+%d", added)).FontSize(11).FontWeight(600).TextColor(t.Success)
			ui.Text(c, fmt.Sprintf("−%d", deleted)).FontSize(11).FontWeight(600).TextColor(t.Danger)
		}
	})
	if row.Clicked() {
		*folded = !*folded
	}
	return !*folded
}

func (a *App) toolboxChanges(c *ui.Context) {
	b := &a.toolbox
	p := b.preview
	if p == nil || a.results.denied == a.detail.Session.Key {
		return
	}
	local := p.turn == worktreePanel
	if local {
		if p.summaryBusy && p.worktree == nil {
			boxNote(c, "正在读取工作树改动…")
			return
		}
		if p.summaryErr != "" {
			boxNote(c, p.summaryErr)
			return
		}
	} else {
		a.refreshTurnResult(c, p)
	}
	s := p.summary.Review.Summary
	if n := resultFiles(s); n > 0 {
		title := fmt.Sprintf("改动文件 · %d 个文件", n)
		if !fileGroup(c, &b.changesFolded, "改动文件", title, s.Added, s.Deleted) {
			ui.Divider(c)
			return
		}
		if local {
			branch := p.worktree.Branch
			if branch == "" {
				branch = "HEAD"
			}
			boxNote(c, branch+" · 工作树未提交改动")
		}
		if !p.filesLoaded && !p.filesBusy && p.filesErr == "" && !p.summaryBusy {
			a.loadResultFiles(p, nil)
		}
		if b.preview == p {
			a.resultReviewSection(c, p, s)
		}
	} else if p.summaryErr != "" || p.summaryBusy || resultPending(p.summary) || resultDiffUnavailable(s) {
		boxTitle(c, "本轮改动")
		switch {
		case p.summaryErr != "":
			boxNote(c, p.summaryErr)
			if fileButton(c, "重试", "重试本轮结果").Clicked() {
				a.loadResultSummary(p)
			}
		case p.summaryBusy || resultPending(p.summary):
			boxNote(c, "正在准备本轮结果…")
		default:
			boxNote(c, resultReviewReason(s))
		}
	} else {
		return
	}
	ui.Divider(c)
}

func (a *App) toolboxFiles(c *ui.Context) {
	b := &a.toolbox
	// Freeze this list while the user is reading it. Summary hydration,
	// streaming responses and context samples must not reorder visible rows.
	if b.files == nil {
		b.files = sessionFiles(a.detail)
		if b.files == nil {
			b.files = []sessionFile{}
		}
	}
	a.toolboxChanges(c)
	if !fileGroup(c, &b.filesFolded, "会话文件", fmt.Sprintf("会话文件 · %d", len(b.files)), 0, 0) {
		return
	}
	if len(b.files) == 0 {
		boxNote(c, "已加载的消息中没有可识别的文件")
		return
	}
	s := a.detail.Session
	end := sidebarMark
	if s.Remote {
		end = copyMark
		boxNote(c, "远端文件可点击复制路径")
	}
	for _, f := range b.files {
		c.Key(f.Path)
		row := ui.ButtonBase(c).Label("会话文件 · "+f.Path).Tooltip(f.Path).FillWidth().MinWidth(0).Clip().Padding(6, 7).Radius(7).Gap(8).AlignItems(ui.Center)
		if row.Hovered() {
			row.Background(c.Theme().SurfaceHover)
		}
		row.Children(func() {
			ui.Icon(c, fileMark).Size(15, 15).TextColor(c.Theme().Accent)
			ui.Column(c).Grow(1).MinWidth(0).Children(func() {
				ui.Text(c, filepath.Base(f.Path)).SingleLine().TruncateMiddle().FillWidth().FontSize(12)
				ui.Text(c, f.Origin+" · "+filepath.Dir(f.Path)).SingleLine().TruncateMiddle().FillWidth().FontSize(10.5).TextColor(c.Theme().TextMuted)
			})
			ui.Icon(c, end).Size(13, 13).TextColor(c.Theme().TextMuted)
		})
		if row.Clicked() {
			if s.Remote {
				c.WriteClipboard(f.Path)
				c.Toast("已复制远端路径")
				continue
			}
			a.openSessionFile(s, f.Path)
			return
		}
	}
}
