package view

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/store"
)

const (
	// summaryPage bounds one summary read. It matches the daemon's own window
	// so a page is the most a fold ever costs, however long the transcript.
	summaryPage = 4000
	// Avoid a burst of expensive turn reads when scrolling past many replies.
	maxVisibleReplyReads = 2
	// summarySweepPages bounds the background price sweep, so opening a very
	// long session cannot queue an unbounded read. Past it the header keeps
	// saying its price is a lower bound.
	summarySweepPages = 40
)

// summarySource reads the folded conversation and, on demand, one turn's
// blocks. The window falls back to folding the transcript when a source does
// not offer it.
type summarySource interface {
	ReadSummary(context.Context, string, int64, int, bool) (source.SummaryWindow, error)
	ReadTurn(context.Context, string, string) (*turnview.Turn, error)
}

// context is the feed's lifetime, so leaving the session stops its reads.
func (feed *conversationFeed) context() context.Context {
	if feed.ctx != nil {
		return feed.ctx
	}
	return context.Background()
}

// earlierAvailable says whether a page above the rows on screen exists. In
// summary mode the summary's own cursor decides it: the event window is only
// the live tail and always reports older events, which the summary may already
// have covered.
func (feed *conversationFeed) earlierAvailable() bool {
	if feed.summaryMode {
		return feed.summaryEarlier
	}
	return feed.hasEarlier
}

// resetSummaryState forgets the rows and prices of a transcript that was
// replaced. Bumping the generation makes a read started before the reset apply
// nothing.
func (feed *conversationFeed) resetSummaryState() {
	feed.summaryGen++
	feed.summaries = nil
	feed.replyPreviews = nil
	feed.loadedTurns = nil
	feed.loadingTurns = nil
	feed.turnErrors = nil
	feed.summaryMode, feed.summaryPending = false, false
	feed.summaryPrev, feed.summaryEarlier = 0, false
	feed.summaryTurns, feed.summarySeen = nil, nil
	feed.summaryCostDone, feed.costSweep = false, false
}

// resetSummary rereads the first page after the transcript was replaced.
func (a *App) resetSummary(feed *conversationFeed) {
	feed.resetSummaryState()
	if summary, ok := a.src.(summarySource); ok {
		a.startSummary(feed, summary)
	}
}

// startSummary reads the first page of folded rows, so a long conversation is
// on screen without folding or transferring its whole transcript.
func (a *App) startSummary(feed *conversationFeed, src summarySource) {
	if feed.summaryMode || feed.summaryPending {
		return
	}
	feed.summaryPending = true
	gen := feed.summaryGen
	win := a.win
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(feed.context(), 20*time.Second)
		defer cancel()
		page, err := src.ReadSummary(ctx, feed.key, 0, summaryPage, true)
		postFrame(win, func() {
			if a.conversationFeed != feed || feed.summaryGen != gen {
				return
			}
			feed.summaryPending = false
			if err != nil {
				// The window folds the transcript itself, as it did before the
				// summary view existed, and prices the session the same way.
				a.loadSessionCost(feed, feed.key, false)
				if win != nil {
					win.Invalidate()
				}
				return
			}
			a.applySummaryWindow(feed, page)
			if win != nil {
				win.Invalidate()
			}
		})
	}()
}

// applySummaryWindow installs a first page: its rows, its cursor, and its
// price. The live tail the follow already holds is folded on top of them.
func (a *App) applySummaryWindow(feed *conversationFeed, page source.SummaryWindow) {
	feed.summaryMode = true
	feed.loading, feed.loadError = false, ""
	feed.setSummaries(page.Turns)
	feed.summaryPrev, feed.summaryEarlier = page.Previous, page.HasEarlier
	feed.summaryCostDone = !page.HasEarlier
	feed.addSummaryCost(page.Turns)
	a.rebuildSummaryDetail(feed, page.Results)
	if feed.summaryEarlier {
		if src, ok := a.src.(summarySource); ok {
			a.sweepSummaryCost(feed, src, page.Previous)
		}
	}
}

// loadEarlierSummary reads the page above the rows on screen. The rows already
// loaded are kept and the older ones go above them, so a reader scrolling up
// never loses what they were looking at.
func (a *App) loadEarlierSummary(src summarySource, feed *conversationFeed) {
	if feed.paging || !feed.summaryMode || !feed.summaryEarlier || feed.summaryPrev == 0 {
		return
	}
	before := feed.summaryPrev
	feed.paging, feed.loadError = true, ""
	gen := feed.summaryGen
	win := a.win
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(feed.context(), 20*time.Second)
		defer cancel()
		page, err := src.ReadSummary(ctx, feed.key, before, summaryPage, true)
		postFrame(win, func() {
			if a.conversationFeed != feed || feed.summaryGen != gen || !feed.paging || feed.summaryPrev != before {
				return
			}
			feed.paging = false
			if errors.Is(err, store.ErrHistoryCursor) {
				if follower, ok := a.src.(windowFollower); ok {
					a.startConversationFeed(follower, feed.key, feed.tail)
				}
				return
			}
			if err != nil {
				feed.loadError = err.Error()
				if win != nil {
					win.Invalidate()
				}
				return
			}
			a.applyEarlierSummary(feed, page)
			if win != nil {
				win.Invalidate()
			}
		})
	}()
}

// applyEarlierSummary prepends a page the reader asked for.
func (a *App) applyEarlierSummary(feed *conversationFeed, page source.SummaryWindow) {
	before := firstTurnKey(a.details[feed.key])
	feed.setSummaries(prependSummaries(page.Turns, feed.summaries))
	feed.summaryPrev, feed.summaryEarlier = page.Previous, page.HasEarlier
	feed.addSummaryCost(page.Turns)
	a.rebuildSummaryDetail(feed, page.Results)
	// A page that adds no row leaves the list unchanged, and no frame follows
	// to notice the reader is still at the top: read on from this one.
	added := firstTurnKey(a.details[feed.key]) != before
	feed.chain, feed.settle = len(page.Turns) > 0, added
}

// Reindex after a prepend: the new slice owns the rows we fill in place.
func (feed *conversationFeed) setSummaries(rows []turnview.TurnView) {
	feed.summaries = rows
	feed.replyPreviews = make(map[string]*turnview.TurnView)
	for i := range rows {
		if rows[i].ReplyTruncated {
			feed.replyPreviews[rows[i].Key] = &rows[i]
		}
	}
}

// Visible reports the last layout. A live tail may replace the detail on every
// frame. Match the visible row by key, waiting only for rows that moved (e.g.
// on prepend), rather than waiting for the entire detail to stop changing.
func (a *App) loadVisibleReplies(turns []*model.Turn) {
	feed := a.conversationFeed
	if feed == nil || !feed.summaryMode || feed.key != a.selected || a.chatOwner != feed.key || len(feed.replyPreviews) == 0 {
		return
	}
	previous := a.completions.rendered
	if previous == nil || previous.Session.Key != feed.key {
		return
	}
	first, last := a.chat.Visible()
	for i := max(0, first); i <= last && i < len(turns); i++ {
		if len(feed.loadingTurns) >= maxVisibleReplyReads {
			return
		}
		t := turns[i]
		if previous != a.detail && (i >= len(previous.Turns) || previous.Turns[i].Key != t.Key) {
			continue
		}
		if t.Summary && feed.replyPreviews[t.Key] != nil && !feed.loadingTurns[t.Key] && feed.turnErrors[t.Key] == "" {
			a.loadSummaryTurn(feed.key, t)
		}
	}
}

// prependSummaries puts an older page above the loaded rows, dropping a turn
// the loaded rows already hold.
func prependSummaries(older, current []turnview.TurnView) []turnview.TurnView {
	seen := make(map[string]bool, len(current))
	for _, t := range current {
		if t.Key != "" {
			seen[t.Key] = true
		}
	}
	out := make([]turnview.TurnView, 0, len(older)+len(current))
	for _, t := range older {
		if t.Key == "" || seen[t.Key] {
			continue
		}
		seen[t.Key] = true
		out = append(out, t)
	}
	return append(out, current...)
}

// rebuildSummaryDetail folds the live tail the follow holds and merges the
// summary rows into it. It runs after every summary change, so the rows and
// the price on screen always come from the same pages.
func (a *App) rebuildSummaryDetail(feed *conversationFeed, results []turnresult.Update) {
	row, ok := a.session(feed.key)
	if !ok {
		return
	}
	events := feed.recent
	if len(feed.earlier) > 0 {
		events = slices.Concat(feed.earlier, feed.recent)
	}
	a.applyEvents(row, engine.TranscriptWindow(events))
	if a.selected == feed.key {
		a.detailLoading = false
	}
	if len(results) > 0 {
		a.applyTurnResults(feed.key, results)
	}
}

// summaryFoldLabel names what a folded row holds. The row is a preview until
// its steps are loaded, so the label stays a count rather than a claim about
// which tools ran.
func summaryFoldLabel(t *model.Turn) string {
	var parts []string
	if t.ToolCount > 0 {
		parts = append(parts, fmt.Sprintf("%d 个工具", t.ToolCount))
	}
	if t.ThinkingCount > 0 {
		parts = append(parts, fmt.Sprintf("%d 段思考", t.ThinkingCount))
	}
	if len(parts) == 0 {
		return "运行步骤"
	}
	return strings.Join(parts, " · ")
}

// turnLoading and turnLoadError report a row's lazy read, so the header can
// show a spinner or offer a retry.
func (a *App) turnLoading(d *model.Detail, t *model.Turn) bool {
	feed := a.conversationFeed
	return feed != nil && d != nil && feed.key == d.Session.Key && t.Key != "" && feed.loadingTurns[t.Key]
}

func (a *App) turnLoadError(d *model.Detail, t *model.Turn) string {
	feed := a.conversationFeed
	if feed == nil || d == nil || feed.key != d.Session.Key || t.Key == "" {
		return ""
	}
	return feed.turnErrors[t.Key]
}

// loadSummaryTurn reads one folded turn's blocks and puts them in place. The
// row keeps its open state, so the work appears under the header the reader
// just clicked.
func (a *App) loadSummaryTurn(key string, t *model.Turn) {
	feed := a.conversationFeed
	src, ok := a.src.(summarySource)
	if !ok || feed == nil || feed.key != key || !feed.summaryMode || t == nil || t.Key == "" {
		return
	}
	if feed.loadingTurns == nil {
		feed.loadingTurns = map[string]bool{}
	}
	if feed.turnErrors == nil {
		feed.turnErrors = map[string]string{}
	}
	if feed.loadingTurns[t.Key] {
		return
	}
	feed.loadingTurns[t.Key] = true
	delete(feed.turnErrors, t.Key)
	turnKey := t.Key
	gen := feed.summaryGen
	win := a.win
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(feed.context(), 20*time.Second)
		defer cancel()
		turn, err := src.ReadTurn(ctx, key, turnKey)
		a.onMain(func() {
			if a.conversationFeed != feed || feed.summaryGen != gen {
				return
			}
			delete(feed.loadingTurns, turnKey)
			a.applyLoadedTurn(feed, turnKey, turn, err)
			if win != nil {
				win.Invalidate()
			}
		})
	}()
}

func (a *App) applyLoadedTurn(feed *conversationFeed, turnKey string, turn *turnview.Turn, err error) {
	// A live frame can have replaced the preview during the read. In that
	// case its newer blocks win. A click during the read sets Open and
	// promotes the same response to an explicit request for the steps.
	d := a.details[feed.key]
	if d == nil {
		return
	}
	current := turnview.Find(d.Turns, turnKey)
	if current == nil || !current.Summary {
		return
	}
	if row := feed.replyPreviews[turnKey]; row != nil && !current.Open && err == nil && turn != nil {
		// Keep the complete Markdown and parts, not potentially large tool logs.
		full := turnview.SummarizeWithLatestReply([]*turnview.Turn{turn})[0]
		reply := finalReply(current)
		if reply != nil && full.Reply != "" && (row.ReplyMessageID == "" || full.ReplyMessageID == row.ReplyMessageID) {
			// Patch both the rendered reply and its backing row. Rebuilding
			// the entire live tail here would also replay unrelated work.
			reply.Text, reply.Parts = full.Reply, full.ReplyParts
			row.Reply, row.ReplyParts, row.ReplyTruncated = full.Reply, full.ReplyParts, false
			delete(feed.replyPreviews, turnKey)
			return
		}
		err = errors.New("没有读到完整回复")
	}
	if err != nil || turn == nil {
		if feed.turnErrors == nil {
			feed.turnErrors = map[string]string{}
		}
		if err != nil {
			feed.turnErrors[turnKey] = err.Error()
		} else {
			feed.turnErrors[turnKey] = "没有读到这一步的内容"
		}
		return
	}
	delete(feed.replyPreviews, turnKey)
	turn.Key = turnKey
	if feed.loadedTurns == nil {
		feed.loadedTurns = map[string]*model.Turn{}
	}
	feed.loadedTurns[turnKey] = turn
	if slices.ContainsFunc(current.Blocks, func(b *model.Block) bool { return b.Steps != nil }) {
		return
	}
	a.rebuildSummaryDetail(feed, nil)
}

// sweepSummaryCost prices the pages above the first one in the background, so
// the header covers the whole session without the window ever transferring
// its transcript. The turns are counted once however many pages or sweeps
// report them.
func (a *App) sweepSummaryCost(feed *conversationFeed, src summarySource, before int64) {
	if feed.costSweep || before == 0 {
		return
	}
	feed.costSweep = true
	gen := feed.summaryGen
	win := a.win
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(feed.context(), 60*time.Second)
		defer cancel()
		pages := 0
		done := false
		for before != 0 && pages < summarySweepPages && ctx.Err() == nil {
			page, err := src.ReadSummary(ctx, feed.key, before, summaryPage, false)
			if err != nil {
				break
			}
			pages++
			next := page.Previous
			a.postSummaryCost(win, feed, gen, page.Turns, false)
			if !page.HasEarlier {
				done = true
				break
			}
			if next == before {
				break
			}
			before = next
		}
		a.postSummaryCost(win, feed, gen, nil, done)
	}()
}

func (a *App) postSummaryCost(win frameUpdater, feed *conversationFeed, gen int, turns []turnview.TurnView, done bool) {
	postFrame(win, func() {
		if a.conversationFeed != feed || feed.summaryGen != gen {
			return
		}
		changed := feed.addSummaryCost(turns)
		if done && !feed.summaryCostDone {
			feed.summaryCostDone, changed = true, true
		}
		if !changed {
			return
		}
		d := a.details[feed.key]
		a.applySummaryCost(feed, d)
		if a.win != nil {
			a.win.Invalidate()
		}
	})
}

// addSummaryCost counts each turn's price once, however many pages report it.
func (feed *conversationFeed) addSummaryCost(turns []turnview.TurnView) bool {
	changed := false
	if feed.summaryTurns == nil {
		feed.summaryTurns = map[string]model.CostSummary{}
	}
	if feed.summarySeen == nil {
		feed.summarySeen = map[string]bool{}
	}
	for _, t := range turns {
		if t.Key == "" || feed.summarySeen[t.Key] {
			continue
		}
		feed.summarySeen[t.Key] = true
		feed.summaryTurns[t.Key] = t.Cost
		changed = true
	}
	return changed
}

// applySummaryCost puts the summary ledger's price on the detail. A turn the
// detail folds in full — the live tail, or one the reader opened — replaces
// the price its summary page reported, because it is the more recent count.
func (a *App) applySummaryCost(feed *conversationFeed, d *model.Detail) {
	if d == nil {
		return
	}
	costs := make(map[string]model.CostSummary, len(feed.summaryTurns))
	for key, cost := range feed.summaryTurns {
		costs[key] = cost
	}
	var extra []model.CostSummary
	for _, t := range d.Turns {
		if t == nil || t.Summary {
			continue
		}
		if t.Key != "" {
			costs[t.Key] = t.Cost
			continue
		}
		extra = append(extra, t.Cost)
	}
	total := model.CostSummary{}
	for _, cost := range costs {
		total = addCost(total, cost)
	}
	for _, cost := range extra {
		total = addCost(total, cost)
	}
	d.Cost = total
	d.CostPartial = !feed.summaryCostDone
	if count := len(costs) + len(extra); count > 0 {
		d.TotalTurns = count
	}
	switch {
	case feed.summaryCostDone:
		a.costs[d.Session.Key] = total
	case len(feed.summaryTurns) > 0:
		// A partial price would look like the session's and then change by
		// itself; the sidebar keeps whatever it last knew.
		delete(a.costs, d.Session.Key)
	}
}

// addCost sums two roll-ups, counting a model once and keeping the unpriced
// names unique.
func addCost(sum, add model.CostSummary) model.CostSummary {
	sum.CostUSD += add.CostUSD
	sum.Input += add.Input
	sum.Output += add.Output
	sum.CacheRead += add.CacheRead
	sum.CacheWrite += add.CacheWrite
	for _, name := range add.Unpriced {
		if !slices.Contains(sum.Unpriced, name) {
			sum.Unpriced = append(sum.Unpriced, name)
		}
	}
	if len(sum.ByModel) == 0 {
		sum.ByModel = slices.Clone(add.ByModel)
		return sum
	}
	for _, usage := range add.ByModel {
		found := false
		for i := range sum.ByModel {
			if sum.ByModel[i].Model != usage.Model {
				continue
			}
			row := &sum.ByModel[i]
			row.Input += usage.Input
			row.Output += usage.Output
			row.CacheRead += usage.CacheRead
			row.CacheWrite += usage.CacheWrite
			row.CostUSD += usage.CostUSD
			row.Unpriced = row.Unpriced || usage.Unpriced
			found = true
			break
		}
		if !found {
			sum.ByModel = append(sum.ByModel, usage)
		}
	}
	return sum
}

// firstTurnKey names the turn at the top of a transcript, so a page can tell
// whether it added a row above or only lengthened the one already there. It
// uses the key rather than the ID, which a collected transcript may not have.
func firstTurnKey(d *model.Detail) string {
	if d == nil || len(d.Turns) == 0 {
		return ""
	}
	return turnStableKey(d.Turns[0])
}
