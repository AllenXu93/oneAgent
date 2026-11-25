package view

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

const (
	// watchEvery is how often a running turn is read back from the source.
	// The stores are cheap to read; the delay keeps a long turn from
	// rebuilding the window on every frame.
	watchEvery = 500 * time.Millisecond
	// sendTimeout covers resuming a collected session and dispatching a
	// remote command, both of which can wait on another process.
	sendTimeout = 2 * time.Minute
)

// send posts the composer's message through the source. It does not insert the
// message locally: the transcript is the source of truth, and a failed send
// must not leave a message that never happened.
func (a *App) send(text string) bool { return a.sendWith(text, false) }

// sendWith is send, and with steer it pulls the message it just queued into
// the running turn as soon as the queue has a turn ID. Ctrl+Enter uses it, so
// one keystroke writes and steers.
func (a *App) sendWith(text string, steer bool) bool {
	if a.detail != nil && a.reviews.key != "" && a.reviews.key == a.selected {
		a.draft = text
		return a.sendReview(a.detail.Session)
	}
	text = strings.TrimSpace(text)
	quotes := append([]string(nil), a.quotes...)
	if (text == "" && len(quotes) == 0 && len(a.attachments) == 0) || a.detail == nil {
		return false
	}
	key := a.selected
	// Another request is still on its way to the source. A running turn is
	// not a reason to wait: the message is queued, and the composer can steer
	// it into the current turn.
	if a.inflight[key] {
		return false
	}
	s, ok := a.session(key)
	if !ok {
		return false
	}
	// One watch per session is enough; it sees the new turn too.
	startWatch := !a.sending[key]

	// Pictures go to the engine as images; other files are named in the
	// prompt, which every engine can read.
	images, files := splitAttachments(a.attachments)
	if s.Remote && len(files) > 0 {
		a.sendErr = "发送到远端会话只支持上传图片。请移除其他本机附件。"
		return false
	}
	// A skill typed after ordinary text still has to lead the message for the
	// agent's CLI to run it.
	if skills, _ := a.engineSkills(s.Engine); len(skills) > 0 {
		text = hoistSkill(text, skills)
	}
	prompt := attachmentPrompt(composeMessage(quotes, text), images, files)
	attachments := append([]string(nil), a.attachments...)

	req := source.SendRequest{
		Key:    key,
		Text:   prompt,
		Images: images,
		Queue:  a.sending[key] || s.Active,
	}
	// "默认" means the session keeps what it has; only a real change is sent.
	if a.modelChoice != "" && a.modelChoice != "默认" && a.modelChoice != a.sessionModel {
		req.Model = a.modelChoice
	}
	if a.effortChoice != "" && a.effortChoice != "默认" && a.effortChoice != a.sessionEffort {
		req.Effort = a.effortChoice
	}
	{
		pending := a.imageSendIDs[key]
		// Queue is chosen from live session state, so it can change while
		// the user retries the same prompt after a missed response.
		logical := req
		logical.Queue = false
		previous := pending.id
		req.RequestID = pending.request(logical, images)
		if req.RequestID != previous {
			pending.queue = req.Queue
		}
		req.Queue = pending.queue
		a.imageSendIDs[key] = pending
	}
	// The running process was started without these, so the message cannot
	// join its turn; it waits for its own. The reason is kept with it so the
	// queued row and the receipt can say why instead of only that it is.
	reason := steerReason(len(images), req.Model != "", req.Effort != "")
	steerable := reason == ""
	a.rememberPrompt(key, text)

	a.inflight[key] = true
	a.sending[key] = true
	a.sendErr = ""
	a.receipt = ""
	a.draft = ""
	a.quotes = nil
	a.attachments = nil
	delete(a.attachmentDrafts, key)
	delete(a.quoteDrafts, key)
	a.chat.FollowEnd = true
	a.scrollToLast = true
	// Show the message now. The transcript cannot confirm it until the machine
	// has it, which for a collected session means resuming it first and for a
	// remote one means another round trip.
	a.echo[key] = echoMessage{Text: prompt, Images: images, At: time.Now()}
	if a.win != nil {
		a.win.Invalidate()
	}

	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		result, err := a.src.Send(ctx, req)
		if err != nil {
			a.onMain(func() {
				delete(a.inflight, key)
				unknown := errors.Is(err, store.ErrSendUnknown)
				if unknown {
					echo := a.echo[key]
					echo.Unknown = true
					a.echo[key] = echo
				} else {
					delete(a.echo, key)
					delete(a.imageSendIDs, key)
				}
				if startWatch {
					delete(a.sending, key)
				}
				if a.selected != key {
					if a.drafts[key] == "" {
						a.drafts[key] = text
					}
					a.quoteDrafts[key] = appendQuotes(quotes, a.quoteDrafts[key]...)
					a.attachmentDrafts[key] = append(attachments, a.attachmentDrafts[key]...)
					return
				}
				a.sendErr = "发送失败：" + err.Error()
				if unknown {
					a.sendErr = "发送结果未知，可用原内容重试查询回执。"
				}
				if a.draft == "" {
					a.draft = text
				}
				a.quotes = appendQuotes(quotes, a.quotes...)
				a.attachments = append(attachments, a.attachments...)
				if a.win != nil {
					a.win.Invalidate()
				}
			})
			return
		}
		if result.Key == "" {
			result.Key = key
		}

		if result.Key != key {
			// A collected session was just adopted: its turn is in the managed
			// session under the new key. Move the selection there, with the
			// history the managed transcript does not hold.
			sessions, listErr := a.src.List(context.Background())
			events, evErr := a.src.Events(ctx, result.Key)
			a.onMain(func() {
				if listErr == nil {
					a.setSessions(sessions)
					a.setListErr("", "")
					a.status = a.src.Status()
				}
				delete(a.inflight, key)
				delete(a.sending, key)
				a.dropPendingKey(key)
				if e, ok := a.echo[key]; ok {
					delete(a.echo, key)
					a.echo[result.Key] = e
				}
				a.sending[result.Key] = true
				delete(a.drafts, key)
				a.selected = result.Key
				a.setSelected(result.Key)
				a.draft = a.drafts[result.Key]
				if strings.TrimSpace(a.draft) != "" {
					a.markEditing(result.Key)
				} else {
					a.resetComposer(result.Key)
				}
				a.detailErr = ""
				if s, ok := a.session(result.Key); ok {
					// A failed read here is transient (the worker may not have
					// written the first event yet); the watch fills it in.
					if evErr == nil {
						a.applyEvents(s, events)
					} else {
						a.applyEvents(s, nil)
					}
				}
				a.chat.FollowEnd = true
				a.scrollToLast = true
				if a.win != nil {
					a.win.Invalidate()
				}
			})
		}

		a.onMain(func() {
			delete(a.inflight, key)
			if a.imageSendIDs[key].id == req.RequestID {
				delete(a.imageSendIDs, key)
			}
			a.receipt = receiptLabel(result.Mode)
			if echo, ok := a.echo[result.Key]; ok {
				echo.TurnID = result.TurnID
				echo.Accepted = true
				if echoLanded(echo, echo.Candidates) {
					delete(a.echo, result.Key)
				} else {
					echo.Candidates = nil
					a.echo[result.Key] = echo
				}
			}
			switch {
			case result.Mode == "queued" && result.TurnID != "":
				// The message waits in the queue card instead of the
				// conversation, so it must not also look like a bubble on its
				// way to the transcript.
				delete(a.echo, result.Key)
				queued := pendingSend{
					Key: result.Key, TurnID: result.TurnID,
					Text: text, Quotes: quotes, Attachments: attachments,
					Steerable: steerable, SteerReason: reason,
				}
				a.addPending(queued)
				if reason != "" {
					a.receipt = "已排队：" + reason + "；本轮结束后自动运行"
				}
				if steer {
					switch {
					case reason != "":
						a.sendErr = "消息已排队：" + reason + "；本轮结束后自动运行"
					case !engineSteers(s.Engine):
						a.receipt = "已排队：这个 agent 不支持中途插入；本轮结束后自动运行"
					default:
						a.steerPending(queued)
					}
				}
			case result.Mode == "steered" && result.TurnID != "":
				a.removePending(result.TurnID)
			}
			if req.Model != "" {
				a.sessionModel = req.Model
			}
			if req.Effort != "" {
				a.sessionEffort = req.Effort
			}
			a.refreshQueued(result.Key)
		})
		if startWatch || result.Key != key {
			a.watch(result.Key)
		}
	}()
	return true
}

// echoMessage is a message on its way to the transcript: what was sent and
// when, so the conversation can show it before the machine stores it.
type echoMessage struct {
	Text       string
	Images     []string
	At         time.Time
	Accepted   bool
	Unknown    bool
	TurnID     string
	Candidates []engine.Event
	// Steered marks a message that joined a running turn. Its turn already
	// holds other user events, so any match means the transcript has it.
	Steered bool
}

// echoLanded reports whether the transcript already holds the message an echo
// stands for. A single user event must agree with the accepted turn and prompt.
func echoLanded(echo echoMessage, events []engine.Event) bool {
	if !echo.Accepted || echo.TurnID == "" {
		return false
	}
	matches := 0
	for _, e := range events {
		if engine.NormalizeType(e.Type) != engine.TypeUser || e.TurnID != echo.TurnID {
			continue
		}
		text, images := splitImageFiles(e.Text)
		count := len(images)
		if len(e.Parts) > 0 {
			var body strings.Builder
			count = 0
			for _, p := range e.Parts {
				switch p.Type {
				case "image":
					count++
				case "text":
					body.WriteString(p.Text)
				}
			}
			text = strings.TrimSpace(body.String())
		}
		// A remote daemon stores the same images under its own paths.
		// An image-only send also has a default prompt added by the daemon.
		if count == len(echo.Images) && (text == echo.Text || (echo.Text == "" && text == engine.ImageOnlyPrompt)) {
			matches++
		}
	}
	if echo.Steered {
		// A steered message lands inside a turn that may already hold the same
		// words; the first match is the one being waited for.
		return matches > 0
	}
	return matches == 1
}

// pendingSend is a message queued behind a running turn. The composer keeps it
// so the user can move it into the turn that is running, as the CLI's /steer
// does, instead of waiting for the next turn, or take it back to edit or
// delete it.
type pendingSend struct {
	Key    string
	TurnID string
	// Text is what the user typed, without the attachment lines added on the
	// way out, and Attachments are the files that went with it, so editing can
	// put both back in the composer.
	Text        string
	Quotes      []string
	Attachments []string
	// Steerable says the message can join the running turn. Pictures and a
	// model or effort change belong to a turn of their own: the running
	// process was started without them. SteerReason says why when it cannot,
	// so the row can explain itself.
	Steerable   bool
	SteerReason string
	Uneditable  bool
}

// steerPrompt is the text a queued message carries into the turn, as the
// transcript will record it: a row refreshed from the queue already holds the
// whole prompt, while one added by this window still has the typed text and
// the pieces it was composed from.
func steerPrompt(p pendingSend) string {
	if len(p.Quotes) == 0 && len(p.Attachments) == 0 {
		return p.Text
	}
	images, files := splitAttachments(p.Attachments)
	return attachmentPrompt(composeMessage(p.Quotes, p.Text), images, files)
}

// steerReason says why a message cannot join the turn that is running; an
// empty reason means it can.
func steerReason(images int, modelChanged, effortChanged bool) string {
	switch {
	case images > 0:
		return "带图片的消息需要单独一轮"
	case modelChanged:
		return "改模型后的第一条消息需要单独一轮"
	case effortChanged:
		return "改推理强度后的第一条消息需要单独一轮"
	}
	return ""
}

// engineSteers reports whether an engine can take a message while a turn
// runs. An engine that only queues input runs the message as its next turn,
// so the composer should not offer to join.
func engineSteers(id string) bool {
	if id == "" {
		return true
	}
	d, err := engine.Lookup(id)
	if err != nil {
		return true
	}
	switch d.Capabilities().Steer {
	case engine.SteerQueued, engine.SteerNone:
		return false
	}
	return true
}

// pendings are one session's queued messages, in the order they were sent.
// The engine's queue holds them; this list is what the composer shows, so a
// turn can have several waiting behind it.
func (a *App) pendings(key string) []pendingSend {
	var out []pendingSend
	for _, p := range a.pending {
		if p.Key == key {
			out = append(out, p)
		}
	}
	return out
}

func (a *App) addPending(p pendingSend) {
	a.removePending(p.TurnID)
	a.pending = append(a.pending, p)
	a.pendingRevision++
}

func (a *App) removePending(turnID string) {
	for i, p := range a.pending {
		if p.TurnID == turnID {
			a.pending = append(a.pending[:i], a.pending[i+1:]...)
			a.pendingRevision++
			return
		}
	}
}

// dropPendingKey forgets a session's queued messages, as when a collected
// session is resumed under a new key and the old queue no longer exists.
func (a *App) dropPendingKey(key string) {
	kept := a.pending[:0]
	for _, p := range a.pending {
		if p.Key != key {
			kept = append(kept, p)
		}
	}
	if len(kept) != len(a.pending) {
		a.pendingRevision++
	}
	a.pending = kept
}

// dropStartedPending forgets queued messages whose turn is already in the
// transcript: the engine started them, so they are no longer waiting to be
// edited or steered.
func (a *App) dropStartedPending(events []engine.Event) {
	if len(a.pending) == 0 {
		return
	}
	started := map[string]bool{}
	for _, e := range events {
		if e.TurnID != "" && engine.NormalizeType(e.Type) == engine.TypeUser {
			started[e.TurnID] = true
		}
	}
	if len(started) == 0 {
		return
	}
	kept := a.pending[:0]
	for _, p := range a.pending {
		if !started[p.TurnID] {
			kept = append(kept, p)
		}
	}
	if len(kept) != len(a.pending) {
		a.pendingRevision++
	}
	a.pending = kept
}

// steerPending moves one queued message into the running turn. If the turn
// finished first the message keeps its own turn, and the receipt says so.
func (a *App) steerPending(p pendingSend) bool {
	if p.TurnID == "" || a.steering == p.TurnID {
		return false
	}
	// Another queued message is being edited or removed; the queue is one
	// file, so wait rather than racing it. Say so instead of doing nothing.
	if a.pendingBusy != "" {
		a.receipt = "另一条排队消息正在处理，请稍后再试"
		if a.win != nil {
			a.win.Invalidate()
		}
		return false
	}
	a.steering = p.TurnID
	a.sendErr = ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		result, err := a.src.Steer(ctx, p.Key, p.TurnID)
		a.onMain(func() {
			if a.steering == p.TurnID {
				a.steering = ""
			}
			switch {
			case err != nil:
				a.sendErr = "转到当前 turn 失败: " + err.Error()
			case result.Mode == "steered":
				a.receipt = "已加入当前 turn"
				a.removePending(p.TurnID)
				// The queue row goes at once, but the transcript only gains
				// the message on the next poll, inside the running turn.
				// Keep it on screen until it lands, so steering does not look
				// like the message was lost.
				if _, busy := a.echo[p.Key]; !busy && result.TurnID != "" {
					a.echo[p.Key] = echoMessage{
						Text: steerPrompt(p), At: time.Now(),
						Accepted: true, TurnID: result.TurnID, Steered: true,
					}
				}
			case result.Mode == "done":
				// The turn ran while the press was on its way; the
				// message is in the transcript already.
				a.receipt = "这条消息已经运行过了"
				a.removePending(p.TurnID)
			case result.Mode == "queued":
				// Nothing took the message mid-turn: the turn just ended,
				// or the CLI refused the input. It keeps its own turn,
				// which starts next.
				a.receipt = "未能加入当前 turn，消息仍按原顺序排队"
			default:
				a.receipt = receiptLabel(result.Mode)
				a.sendErr = "没有加入当前 turn，消息仍在队列"
			}
			a.refreshQueued(p.Key)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
	return true
}

// editPending takes one queued message out of the queue and puts it back in
// the composer, with its attachments, so the user can change it and send it
// again. The queue is the engine's, so taking it back is a real removal; a
// message that already started reports that instead.
func (a *App) editPending(p pendingSend) {
	if p.TurnID == "" || p.Uneditable || a.pendingBusy == p.TurnID || a.steering == p.TurnID {
		return
	}
	a.pendingBusy = p.TurnID
	a.sendErr = ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		err := a.src.RemoveQueued(ctx, p.Key, p.TurnID)
		a.onMain(func() {
			if a.pendingBusy == p.TurnID {
				a.pendingBusy = ""
			}
			if err != nil {
				a.sendErr = "编辑排队消息失败: " + err.Error()
			} else {
				a.removePending(p.TurnID)
				a.restorePending(p.Key, []pendingSend{p})
				a.receipt = "已取回排队消息，修改后可重新发送"
			}
			a.refreshQueued(p.Key)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// restorePending puts a taken-back queued message where the user can edit and
// send it again: the composer when its session is open, otherwise that
// session's kept draft.
func (a *App) restorePending(key string, items []pendingSend) {
	var texts, quotes, attachments []string
	for _, p := range items {
		if p.Text != "" {
			texts = append(texts, p.Text)
		}
		quotes = appendQuotes(quotes, p.Quotes...)
		attachments = append(attachments, p.Attachments...)
	}
	text := strings.Join(texts, "\n\n")
	if key != a.selected {
		if text != "" {
			if a.drafts[key] != "" {
				a.drafts[key] += "\n\n" + text
			} else {
				a.drafts[key] = text
			}
		}
		a.attachmentDrafts[key] = append(a.attachmentDrafts[key], attachments...)
		a.quoteDrafts[key] = appendQuotes(a.quoteDrafts[key], quotes...)
		return
	}
	if text != "" {
		if a.draft != "" {
			a.draft += "\n\n" + text
		} else {
			a.draft = text
		}
	}
	a.attachments = append(a.attachments, attachments...)
	a.quotes = appendQuotes(a.quotes, quotes...)
	a.chat.FollowEnd = true
	a.scrollToLast = true
}

// deletePending removes one queued message without putting it anywhere.
func (a *App) deletePending(p pendingSend) {
	if p.TurnID == "" || a.pendingBusy == p.TurnID || a.steering == p.TurnID {
		return
	}
	a.pendingBusy = p.TurnID
	a.sendErr = ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		err := a.src.RemoveQueued(ctx, p.Key, p.TurnID)
		a.onMain(func() {
			if a.pendingBusy == p.TurnID {
				a.pendingBusy = ""
			}
			if err != nil {
				a.sendErr = "删除排队消息失败: " + err.Error()
			} else {
				a.removePending(p.TurnID)
				a.receipt = "已删除排队消息"
			}
			a.refreshQueued(p.Key)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// stopTurn ends the turn that is running now without closing the session:
// messages queued behind it are not dropped and run next, and a later message
// continues the same conversation.
func (a *App) stopTurn() {
	key := a.selected
	if key == "" || a.stopping[key] {
		return
	}
	turnID := a.runningTurnID(key)
	if turnID == "" {
		a.sendErr = "还没拿到当前 turn 的信息，请稍后再试"
		return
	}
	queued := len(a.pendings(key))
	a.stopping[key] = true
	a.sendErr = ""
	a.receipt = ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		err := a.src.CancelTurn(ctx, key, turnID)
		a.onMain(func() {
			delete(a.stopping, key)
			switch {
			case err != nil:
				a.sendErr = "停止失败: " + err.Error()
			case queued > 0:
				a.receipt = "已停止；排队消息会继续发送"
			default:
				a.receipt = "已停止当前 turn"
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// runningTurnID is the turn the session is running now, as the window last
// read it. A turn without an ID cannot be cancelled by the worker.
func (a *App) runningTurnID(key string) string {
	d := a.details[key]
	if d == nil {
		return ""
	}
	for i := len(d.Turns) - 1; i >= 0; i-- {
		t := d.Turns[i]
		if t.ID == "" {
			continue
		}
		if turnRunning(t, d) {
			return t.ID
		}
	}
	return ""
}

// watch polls a running turn until the source says it is no longer active and
// its events have stopped growing. Remote sessions get a longer quiet period
// because their daemon uploads on its own schedule.
func (a *App) watch(key string) {
	if _, streaming := a.src.(windowFollower); streaming && a.win != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	started := time.Now()
	last := ""
	idle := 0
	found := false
	active := true
	remote := false
	if s, ok := a.session(key); ok {
		remote = s.Remote
	}
	// The daemon pushes both local and remote transcripts; a remote one comes
	// through its gateway connection. A source that cannot follow, such as one
	// without a daemon, keeps the polling path below.
	if src, ok := a.src.(interface {
		Follow(context.Context, string, func(bool, []engine.Event)) error
	}); ok {
		// A page is cumulative, so a burst of tokens needs one repaint, not one
		// per page: drop pages that arrive within a frame of the last one. The
		// stream's last page still shows, because finishing reads the whole
		// transcript once more.
		lastPaint := time.Time{}
		err := src.Follow(ctx, key, func(_ bool, events []engine.Event) {
			if time.Since(lastPaint) < 33*time.Millisecond {
				return
			}
			lastPaint = time.Now()
			a.onMain(func() {
				if row, ok := a.session(key); ok {
					a.applyEvents(row, events)
				}
				if a.win != nil {
					a.win.Invalidate()
				}
			})
		})
		if err == nil || ctx.Err() != nil {
			a.finishWatch(key)
			return
		}
	}
	minimum := 2 * time.Second
	if remote {
		minimum = 15 * time.Second
	}

	// The list is a much heavier query than the transcript (on a remote
	// machine it crosses the network), so it is read every few ticks while the
	// events are read every tick.
	listEvery := 6
	var sessions []model.Session
	var listErr error

	for tick := 0; ; tick++ {
		select {
		case <-ctx.Done():
			a.finishWatch(key)
			return
		case <-time.After(watchEvery):
		}

		a.src.Refresh(ctx)
		events, evErr := a.src.Events(ctx, key)
		signature := eventSignature(events)
		changed := signature != last
		if changed {
			last, idle = signature, 0
		} else {
			idle++
		}

		listRan := tick%listEvery == 0
		if listRan {
			sessions, listErr = a.src.List(ctx)
			if listErr == nil {
				for _, s := range sessions {
					if s.Key == key {
						found, active, remote = true, s.Active, s.Remote
						if remote {
							minimum = 15 * time.Second
						}
						break
					}
				}
			}
		}

		// The closure runs later on the window's thread; copy what this
		// iteration read so the next loop cannot change it underneath.
		ev, err, eventsChanged := events, evErr, changed
		list, listError, listed := sessions, listErr, listRan
		a.onMain(func() {
			if listed && listError == nil {
				a.setSessions(list)
				a.setListErr("", "")
				a.status = a.src.Status()
			}
			if err == nil && eventsChanged {
				if s, ok := a.session(key); ok {
					a.applyEvents(s, ev)
				}
			}
			if listed || (err == nil && eventsChanged) {
				if a.win != nil {
					a.win.Invalidate()
				}
			}
		})

		if time.Since(started) >= minimum && found && !active && idle >= 2 {
			break
		}
	}
	a.finishWatch(key)
}

func (a *App) finishWatch(key string) {
	a.onMain(func() {
		delete(a.sending, key)
		updated := a.sessionUpdated(key)
		if events, err := a.src.Events(context.Background(), key); err == nil {
			if n := len(events); n > 0 && events[n-1].Time.After(updated) {
				updated = events[n-1].Time
			}
			if s, ok := a.session(key); ok {
				a.applyEvents(s, events)
			}
		}
		// A turn the user started in this window is read when it finishes,
		// even if another session is open by then.
		a.markRead(key, updated)
		if a.selected == key {
			a.chat.FollowEnd = false
			a.chat.ScrollToEnd()
		}
		if a.win != nil {
			a.win.Invalidate()
		}
	})
}

// sessionUpdated is the row's latest update time, zero when it is gone.
func (a *App) sessionUpdated(key string) time.Time {
	for _, s := range a.sessions {
		if s.Key == key {
			return s.Updated
		}
	}
	return time.Time{}
}

// eventSignature also notices recovered attachments in earlier messages, whose
// count and final event can stay unchanged after reading the native transcript.
func eventSignature(events []engine.Event) string {
	h := fnv.New64a()
	enc := json.NewEncoder(h)
	for _, e := range events {
		_ = enc.Encode(e)
	}
	return fmt.Sprintf("%d|%x", len(events), h.Sum64())
}

func receiptLabel(mode string) string {
	switch mode {
	case "":
		return ""
	case "queued":
		return "已排队，当前 turn 结束后运行"
	case "steered":
		return "已加入当前 turn"
	case "started":
		return "已开始"
	case "done":
		return "已完成"
	default:
		return mode
	}
}

// onMain applies state changes on the thread that builds the window. Without a
// window, as in tests, it runs now.
func (a *App) onMain(fn func()) {
	if a.win != nil {
		a.win.Update(fn)
		return
	}
	fn()
}
