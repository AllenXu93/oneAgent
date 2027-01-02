package view

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/engine/driver/message"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo"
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
func (a *App) send(text string) bool { return a.sendWith(text, a.display.Behavior.PreferSteer) }

// sendWith is send, and with steer it pulls the message it just queued into
// the running turn as soon as the queue has a turn ID.
func (a *App) sendWith(text string, steer bool) bool {
	// Button sends and Ctrl+Enter bypass the slash menu. Keep side questions
	// and review controls out of the normal turn queue.
	if a.detail != nil && a.reviews.key != a.selected {
		if cmd, args, ok := slashCommandAt(a.conversationSlashCommands(), strings.TrimSpace(text)); ok && (cmd.name == "btw" || cmd.name == "review") {
			a.draft = ""
			a.slash = slashState{}
			cmd.run(args)
			return a.draft == ""
		}
	}
	sent := a.sendDraft(text, steer, nil)
	if sent {
		a.closeTrace()
	}
	return sent
}

func (a *App) sendAnnotation(quote draftQuote) bool {
	if strings.TrimSpace(quote.Text) == "" || (a.reviews.key != "" && a.reviews.key == a.selected) {
		return false
	}
	return a.sendDraft("", false, &quote)
}

func (a *App) sendDraft(text string, steer bool, annotation *draftQuote) bool {
	if a.detail != nil && a.reviews.key != "" && a.reviews.key == a.selected {
		a.draft = text
		return a.sendReview(a.detail.Session)
	}
	text = strings.TrimSpace(text)
	quotes := slices.Clone(a.quotes)
	attachments := slices.Clone(a.attachments)
	if annotation != nil {
		quotes = []draftQuote{*annotation}
		attachments = nil
	}
	if (text == "" && len(quotes) == 0 && len(attachments) == 0) || a.detail == nil {
		return false
	}
	key := a.selected
	originalText := text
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
	// Pictures go to the engine as images; other files are named in the
	// prompt, which every engine can read.
	images, files := splitAttachments(attachments)
	if s.Remote && len(files) > 0 {
		a.sendErr = "发送到远端会话只支持上传图片。请移除其他本机附件。"
		return false
	}
	// A skill typed after ordinary text still has to lead the message for the
	// agent's CLI to run it.
	if skills, _ := a.engineSkills(s.Engine); len(skills) > 0 {
		text = hoistSkill(text, skills)
	}
	prompt := engine.EncodePrompt(s.Engine, composeMessage(quotes, text), images, files)

	req := source.SendRequest{
		PromptSuggestions: annotation == nil && a.wantSuggestion(s, text),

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
	if prefs, ok := a.src.(sessionSpeedPrefs); ok && s.Engine == "codex" {
		savedSpeed := prefs.SessionSpeed(key)
		if info, found := a.engineInfo(s.Engine); found {
			req.ServiceTier = codexSpeed(info, a.composerModel(), savedSpeed)
		} else {
			// A catalog failure does not change an explicit setting the user saved.
			req.ServiceTier = savedSpeed
		}
	}
	{
		pending := a.imageSendIDs[key]
		// Queue is chosen from live session state, so it can change while
		// the user retries the same prompt after a missed response.
		logical := req
		logical.Queue = false
		logical.PromptSuggestions = false
		previous := pending.id
		req.RequestID = pending.request(logical, images)
		if req.RequestID != previous {
			pending.queue = req.Queue
		}
		req.Queue = pending.queue
		a.imageSendIDs[key] = pending
	}
	if annotation != nil {
		a.rememberPrompt(key, annotation.Comment)
	} else {
		a.rememberPrompt(key, text)
	}
	a.forgetFailure(key, req.RequestID)
	target := s.Machine
	if target == "" {
		target = "本机"
	}
	a.dispatchMessage(s, outgoingMessage{target: target + " · " + s.CWD + " · " + s.Engine, req: req, text: originalText, attachments: attachments, quotes: quotes, steer: steer}, annotation, false)
	return true
}

func (a *App) dispatchMessage(s model.Session, msg outgoingMessage, annotation *draftQuote, retry bool) {
	a.dismissSuggestion()
	req := msg.req
	key := req.Key
	draftKey := a.composerDraftKey()
	text, quotes, attachments, steer := msg.text, msg.quotes, msg.attachments, msg.steer
	startWatch := !a.sending[key]
	working := s.Active || a.sending[key] || len(a.pendings(key)) > 0
	reason := steerReason(s.Engine, len(req.Images), req.Model != "", req.Effort != "")
	steerable := reason == "" && req.ServiceTier == ""
	a.inflight[key] = true
	a.sending[key] = true
	a.sendErr = ""
	a.receipt = ""
	a.reviews.picker = nil
	if annotation == nil && !retry {
		a.draft = ""
		a.quotes = nil
		if a.annotations.anchor == "" {
			a.annotations = annotationPanel{}
		}
		a.attachments = nil
		delete(a.drafts, draftKey)
		delete(a.attachmentDrafts, draftKey)
		delete(a.quoteDrafts, draftKey)
	}
	// What is on screen now cannot be this message, so it is not its echo.
	before := a.seenMessages(key)
	optimistic := echoMessage{Text: req.Text, Images: req.Images, At: time.Now(), RequestID: req.RequestID, Before: before}
	var localID string
	a.resetAttachmentsScroll()
	if working {
		// A queued message belongs to the queue card from the start. Its id is
		// local until the source names the turn the queue holds it behind.
		// A manual resubmission with the same request ID replaces its
		// unknown echo. Both rows would otherwise have the same UI key.
		if prior := a.echo[key]; prior.RequestID == req.RequestID {
			delete(a.echo, key)
		}
		localID = pendingLocalPrefix + req.RequestID
		a.addPending(pendingSend{
			Engine: s.Engine,
			Key:    key, TurnID: localID, Text: text, Quotes: quotes,
			Attachments: attachments, Steerable: steerable, SteerReason: reason,
			ServiceTier: req.ServiceTier, sending: &optimistic,
		})
	} else {
		// Show the message now. The transcript cannot confirm it until the
		// machine has it, which for a collected session means resuming it
		// first and for a remote one means another round trip.
		a.echo[key] = optimistic
		if !a.display.Behavior.KeepPosition {
			a.chat.FollowEnd = true
			a.scrollToLast = true
		}
	}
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
				if localID != "" {
					a.removePending(localID)
				}
				unknown := errors.Is(err, store.ErrSendUnknown)
				if startWatch {
					delete(a.sending, key)
				}
				if a.seenMessages(key)[req.RequestID] {
					// The transcript can beat even an unsuccessful response.
					delete(a.imageSendIDs, key)
					a.invalidate()
					return
				}
				if unknown {
					echo := a.echo[key]
					if echo.Text == "" && localID != "" {
						echo = optimistic
					}
					if echo.RequestID == req.RequestID {
						echo.Unknown = true
						a.echo[key] = echo
					}
				} else {
					if a.echo[key].RequestID == req.RequestID {
						delete(a.echo, key)
					}
					delete(a.imageSendIDs, key)
				}
				if annotation != nil {
					if a.composerDraftKey() == draftKey {
						a.sendErr = "发送失败：" + err.Error()
						if unknown {
							a.sendErr = "未能确认批注是否已发送，请先查看会话，避免重复发送。"
						}
					}
				} else {
					msg.unknown = unknown
					msg.problem = err.Error()
					a.rememberFailure(msg)
				}
				if a.win != nil {
					a.win.Invalidate()
				}
			})
			return
		}
		if result.Key == "" {
			result.Key = key
		}

		if annotation != nil {
			a.onMain(func() {
				if a.composerDraftKey() == draftKey {
					a.removeQuote(annotation.Source)
				} else if saved := a.quoteDrafts[draftKey]; len(saved) > 0 {
					if i := quoteIndex(saved, annotation.Source); i >= 0 {
						a.quoteDrafts[draftKey] = slices.Delete(saved, i, i+1)
					}
				}
			})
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
				// The optimistic queue row belongs to the message, not to the
				// key the session had before it was adopted.
				if localID != "" {
					a.retargetPending(localID, result.Key)
				}
				a.dropPendingKey(key)
				if e, ok := a.echo[key]; ok {
					delete(a.echo, key)
					a.echo[result.Key] = e
				}
				a.sending[result.Key] = true
				if saved := a.drafts[key]; saved != "" && a.drafts[result.Key] == "" {
					a.drafts[result.Key] = saved
				}
				a.quoteDrafts[result.Key] = appendQuotes(a.quoteDrafts[result.Key], a.quoteDrafts[key]...)
				a.attachmentDrafts[result.Key] = append(a.attachmentDrafts[result.Key], a.attachmentDrafts[key]...)
				delete(a.drafts, key)
				delete(a.quoteDrafts, key)
				delete(a.attachmentDrafts, key)
				if a.reviews.draftOwner == key {
					a.reviews.draftOwner = result.Key
				}
				if a.selected != key {
					return
				}
				a.tabSelected(result.Key)
				a.selected = result.Key
				a.setSelected(result.Key)
				if a.reviews.draftOwner == result.Key {
					a.reviews.draftOwner = ""
				}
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
			// A send that never starts because another writer holds the session
			// can put its message back in the composer. Remember which turns
			// came from this window so another client's send is left alone.
			if result.TurnID != "" {
				if a.sentTurns == nil {
					a.sentTurns = map[string]bool{}
				}
				a.sentTurns[unsentTurn(result.Key, "id:"+result.TurnID)] = true
			}
			receipt := receiptLabel(result.Mode)
			queued := pendingSend{
				Engine: s.Engine,
				Key:    result.Key, TurnID: result.TurnID,
				Text: text, Quotes: quotes, Attachments: attachments,
				Steerable: steerable, SteerReason: reason,
				ServiceTier: req.ServiceTier,
			}
			detail := a.details[result.Key]
			if result.Mode == "queued" && result.TurnID != "" {
				delete(a.echo, result.Key)
				switch {
				case hasStartedPrompt(detail, result.TurnID):
					// The transcript can arrive ahead of the queue receipt.
					a.removePending(localID)
					receipt = receiptLabel("started")
				default:
					if !a.renamePending(localID, result.TurnID) {
						a.addPending(queued)
					}
					if reason != "" {
						receipt = "已排队：" + reason + "；本轮结束后自动运行"
					}
					if steer {
						switch {
						case reason != "":
							if a.selected == result.Key {
								a.sendErr = "消息已排队：" + reason + "；本轮结束后自动运行"
							}
						case !engineSteers(s.Engine):
							receipt = "已排队：这个 agent 不支持中途插入；本轮结束后自动运行"
						default:
							a.steerPending(queued)
						}
					}
				}
			} else {
				a.removePending(localID)
				if result.Mode == "steered" {
					a.removePending(result.TurnID)
				}
				echo, show := a.echo[result.Key]
				if localID != "" && (result.Mode == "steered" || !hasStartedPrompt(detail, result.TurnID)) {
					echo = optimistic
					show = true
				}
				if show {
					echo.TurnID, echo.Accepted = result.TurnID, true
					echo.Steered = result.Mode == "steered"
					a.echo[result.Key] = echo
				}
			}
			if a.selected == result.Key {
				a.receipt = receipt
				if req.PromptSuggestions {
					a.followSuggestion(result.Key, result.TurnID)
				}
				if req.Model != "" {
					a.sessionModel = req.Model
				}
				if req.Effort != "" {
					a.sessionEffort = req.Effort
				}
			}
			a.refreshQueued(result.Key)
		})
		if startWatch || result.Key != key {
			a.watch(result.Key)
		}
	}()
}

// echoMessage is a message on its way to the transcript: what was sent and
// when, so the conversation can show it before the machine stores it.
type echoMessage struct {
	Text     string
	Images   []string
	At       time.Time
	Accepted bool
	Unknown  bool
	TurnID   string
	// RequestID is the identity the send carried. A source that records it on
	// the user event lets the echo find its own copy without guessing.
	RequestID string
	// Steered marks a message that joined a running turn. Its turn already
	// holds other user events, so the time tells the new message from an older
	// one with the same words.
	Steered bool
	// Before is the identity of every message on screen when this one was
	// sent. Sending the same words twice must not let the older copy stand for
	// the new echo, which would clear it before its own message arrived.
	Before map[string]bool
}

// echoSkew bounds the clock difference between this window and the machine
// that wrote the event when a message is matched by time. It stays small: a
// wide window would let a repeated message from minutes ago satisfy a fresh
// echo.
const echoSkew = 60 * time.Second

// echoLanded reports whether the transcript already holds the message an echo
// stands for. The request ID is tried first; otherwise the turn, the normalized
// text and the number of pictures decide.
func echoLanded(echo echoMessage, events []engine.Event) bool {
	for _, e := range events {
		if engine.NormalizeType(e.Type) != engine.TypeUser {
			continue
		}
		// A message that was already on screen when this send started is not
		// the copy being waited for, however alike the words are.
		if len(echo.Before) > 0 && (echo.Before[e.MessageID] || echo.Before[e.NativeMessageID]) {
			continue
		}
		if echo.RequestID != "" && (e.MessageID == echo.RequestID || e.NativeMessageID == echo.RequestID) {
			return true
		}
		if !echoMatches(echo, e) {
			continue
		}
		if echo.TurnID != "" {
			// The accepted turn names the message; a steered one shares its
			// turn with messages that came before, so it must also be fresh.
			if e.TurnID == echo.TurnID && (!echo.Steered || echoFresh(e, echo.At)) {
				return true
			}
			continue
		}
		// The source has not named a turn for this message yet. A matching
		// message at or after the send is the one being shown.
		if echoFresh(e, echo.At) {
			return true
		}
	}
	return false
}

// echoFresh reports whether an event was written at or after the echo. A
// source that leaves the time unset is not evidence either way, so it counts.
func echoFresh(e engine.Event, at time.Time) bool {
	return e.Time.IsZero() || !e.Time.Before(at.Add(-echoSkew))
}

// echoMatches compares a collected user event with what the composer sent. The
// engines and the daemon rewrite whitespace and attachment lines, so the text
// is compared normalized, and the pictures by count: a remote daemon stores
// them under its own paths.
func echoMatches(echo echoMessage, e engine.Event) bool {
	text, images := message.SplitImages(e.Text)
	count := len(images)
	parts := e.Parts
	if len(parts) == 0 && count == 0 && len(echo.Images) > 0 {
		parts, _ = engine.MessageParts(text)
	}
	if len(parts) > 0 {
		var body strings.Builder
		count = 0
		for _, p := range parts {
			switch p.Type {
			case "image":
				count++
			case "text":
				body.WriteString(p.Text)
			}
		}
		text = body.String()
	}
	if count != len(echo.Images) {
		return false
	}
	want := normalizeText(echo.Text)
	got := normalizeText(text)
	// An image-only send also has a default prompt added by the daemon.
	return got == want || (want == "" && got == normalizeText(engine.ImageOnlyPrompt))
}

// seenMessages collects the user messages already on screen for a session, by
// the identities a stored event carries. An echo records them when it is
// created so its own copy can be told from one that was there before.
func (a *App) seenMessages(key string) map[string]bool {
	seen := map[string]bool{}
	if d := a.details[key]; d != nil {
		for _, t := range d.Turns {
			for _, b := range t.Blocks {
				if b.Kind == model.BlockUser && b.NativeID != "" {
					seen[b.NativeID] = true
				}
			}
		}
	}
	if feed := a.conversationFeed; feed != nil && feed.key == key {
		for _, e := range feed.recent {
			if e.MessageID != "" {
				seen[e.MessageID] = true
			}
			if e.NativeMessageID != "" {
				seen[e.NativeMessageID] = true
			}
		}
	}
	return seen
}

// normalizeText ignores the whitespace an engine or transport may have
// rewritten in a prompt, so the transcript copy is still recognized.
func normalizeText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

const pendingLocalPrefix = "local:"

// pendingSend is a message queued behind a running turn. The transcript shows it
// so the user can move it into the turn that is running, as the CLI's /steer
// does, instead of waiting for the next turn, or take it back to edit or
// delete it.
type pendingSend struct {
	Engine string
	Key    string
	TurnID string
	// Text is what the user typed, without the attachment lines added on the
	// way out, and Attachments are the files that went with it, so editing can
	// put both back in the composer.
	Text        string
	Quotes      []draftQuote
	Attachments []string
	// SteerReason describes message restrictions. ExternalWriter is temporary
	// and changes independently as the queue moves on to another turn.
	ExternalWriter bool
	Steerable      bool
	SteerReason    string
	ServiceTier    string
	Uneditable     bool
	sending        *echoMessage
}

const speedSteerReason = "切换 Fast / 标准速度的消息需要单独一轮"

func (p pendingSend) awaitingReceipt() bool {
	return strings.HasPrefix(p.TurnID, pendingLocalPrefix)
}

func (p pendingSend) rowKey() string {
	if p.awaitingReceipt() {
		return p.TurnID
	}
	return "id:" + p.TurnID
}

// hasStartedPrompt checks the visible transcript, including summary rows.
func hasStartedPrompt(d *model.Detail, turnID string) bool {
	if d == nil || turnID == "" {
		return false
	}
	for _, turn := range d.Turns {
		if turn.ID != turnID && turn.Key != "id:"+turnID {
			continue
		}
		return slices.ContainsFunc(turn.Blocks, func(b *model.Block) bool { return b.Kind == model.BlockUser })
	}
	return false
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
	return engine.EncodePrompt(p.Engine, composeMessage(p.Quotes, p.Text), images, files)
}

// steerReason says why a message cannot join the turn that is running; an
// empty reason means it can.
func steerReason(engineID string, images int, modelChanged, effortChanged bool) string {
	switch {
	case images > 0 && !engine.CapabilitiesOf(engineID).SteerImages:
		return "这个 Agent 的图片消息需要单独一轮"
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
// The engine's queue holds them; this list is what the conversation shows, so a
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
	if turnID == "" {
		return
	}
	for i, p := range a.pending {
		if p.TurnID == turnID {
			a.pending = append(a.pending[:i], a.pending[i+1:]...)
			a.pendingRevision++
			return
		}
	}
}

// renamePending gives an optimistic queue row the turn ID the source reported,
// so it stays in the queue area without being added a second time.
func (a *App) renamePending(oldID, newID string) bool {
	if oldID == "" || newID == "" || oldID == newID {
		return false
	}
	for i := range a.pending {
		if a.pending[i].TurnID == oldID {
			a.pending[i].TurnID = newID
			a.pending[i].sending = nil
			a.pendingRevision++
			return true
		}
	}
	return false
}

// retargetPending moves one queue row to the key of the session that adopted
// it, before the pre-adoption key's rows are dropped.
func (a *App) retargetPending(turnID, key string) {
	for i := range a.pending {
		if a.pending[i].TurnID == turnID {
			a.pending[i].Key = key
			a.pendingRevision++
			return
		}
	}
}

func (a *App) pendingByID(turnID string) (pendingSend, bool) {
	for _, p := range a.pending {
		if p.TurnID == turnID {
			return p, true
		}
	}
	return pendingSend{}, false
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

// dropStartedPending replaces queue rows only once their prompt is visible.
func (a *App) dropStartedPending(d *model.Detail, events []engine.Event) {
	if d == nil {
		return
	}
	key := d.Session.Key
	if len(a.failedSends[key]) > 0 {
		for _, e := range events {
			if e.Type == engine.TypeUser {
				for _, id := range []string{e.MessageID, e.NativeMessageID} {
					if id != "" {
						a.forgetFailure(key, id)
						if a.imageSendIDs[key].id == id {
							delete(a.imageSendIDs, key)
						}
					}
				}
			}
		}
	}
	if len(a.pending) == 0 {
		return
	}
	kept := a.pending[:0]
	for _, p := range a.pending {
		started := p.Key == d.Session.Key && (hasStartedPrompt(d, p.TurnID) ||
			p.sending != nil && echoLanded(*p.sending, events))
		if !started {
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
	if p.TurnID == "" || p.awaitingReceipt() || a.steering == p.TurnID {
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
	before := a.seenMessages(p.Key)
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
				if strings.Contains(err.Error(), "switching Codex speed needs a turn of its own") ||
					(p.ServiceTier != "" && strings.Contains(err.Error(), "needs a turn of its own")) {
					a.sendErr = "消息已排队：" + speedSteerReason + "；本轮结束后自动运行"
					for i := range a.pending {
						if a.pending[i].TurnID == p.TurnID {
							a.pending[i].Steerable = false
							a.pending[i].SteerReason = speedSteerReason
							a.pendingRevision++
							break
						}
					}
				} else {
					a.sendErr = "加入本轮失败：" + err.Error()
				}
			case result.Mode == "steered":
				a.receipt = "已加入本轮"
				a.removePending(p.TurnID)
				if s, ok := a.session(p.Key); ok && a.wantSuggestion(s, p.Text) {
					a.followSuggestion(p.Key, result.TurnID)
				}
				// The queue row goes at once, but the transcript only gains
				// the message on the next poll, inside the running turn.
				// Keep it on screen until it lands, so steering does not look
				// like the message was lost.
				// Restored rows may contain images whose paths are unavailable locally.
				if _, busy := a.echo[p.Key]; !busy && result.TurnID != "" && !p.Uneditable {
					images, _ := splitAttachments(p.Attachments)
					a.echo[p.Key] = echoMessage{
						Text: steerPrompt(p), Images: images, At: time.Now(),
						Accepted: true, TurnID: result.TurnID, Steered: true,
						Before: before,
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
				a.receipt = "已保留在队列中，将按原顺序发送"
			default:
				a.receipt = receiptLabel(result.Mode)
				a.sendErr = "没有加入本轮，消息仍在队列"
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
	a.takeBackPending(p, nil)
}

// Transfer only after the worker confirms removal. If the turn already
// started, leave the clipboard and the user's active window untouched.
func (a *App) takeBackPending(p pendingSend, transfer func()) {
	if p.TurnID == "" || p.awaitingReceipt() || p.Uneditable || a.pendingBusy != "" || a.steering != "" {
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
				a.sendErr = "取回排队消息失败: " + err.Error()
			} else {
				a.removePending(p.TurnID)
				a.restorePending(p.Key, []pendingSend{p})
				a.receipt = "已取回排队消息，修改后可重新发送"
				if transfer != nil && a.selected == p.Key {
					transfer()
					a.receipt = "已移出队列并复制，请在 Codex 原对话粘贴发送"
				}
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
	var texts, attachments []string
	var quotes []draftQuote
	for _, p := range items {
		if p.Text != "" {
			texts = append(texts, p.Text)
		}
		quotes = appendQuotes(quotes, p.Quotes...)
		attachments = appendAttachments(attachments, p.Attachments...)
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
		a.attachmentDrafts[key] = appendAttachments(a.attachmentDrafts[key], attachments...)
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
	a.attachments = appendAttachments(a.attachments, attachments...)
	a.quotes = appendQuotes(a.quotes, quotes...)
	a.chat.FollowEnd = true
	a.scrollToLast = true
}

// confirmDeletePending asks before dropping a queued message. Deletion is
// the one queue action that puts nothing back — taking it back for editing
// restores the text, deleting loses it — so a stray click on the small icon
// must not silently lose a written message.
func (a *App) confirmDeletePending(p pendingSend) {
	if a.win != nil {
		choice, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent:  a.win,
			Title:   "删除这条排队消息？",
			Message: "删除后内容不会保留；想修改它，可以用旁边的「取回编辑」。",
			Buttons: []string{"删除", "取消"}, DefaultButton: 1, CancelButton: 1,
		})
		if err != nil || choice.Button != 0 {
			return
		}
	}
	a.deletePending(p)
}

// deletePending removes one queued message without putting it anywhere.
func (a *App) deletePending(p pendingSend) {
	if p.TurnID == "" || p.awaitingReceipt() || a.pendingBusy == p.TurnID || a.steering == p.TurnID {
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
		a.sendErr = "正在获取本轮信息，请稍后再试"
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
			if a.selected != key {
				return
			}
			switch {
			case err != nil:
				a.sendErr = "停止失败: " + err.Error()
			case queued > 0:
				a.receipt = "已停止本轮，排队消息会继续发送"
			default:
				a.receipt = "已停止本轮"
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
		if a.turnRunning(t, d) {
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
	// The loop runs off the window's thread, so it does not read the rows
	// here; a remote session's key says it is one, as session() also assumes.
	remote := strings.HasPrefix(key, "r:")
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
		if events, err := a.readKeyEvents(context.Background(), key); err == nil {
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
		// Where the conversation sits is the reader's: a list following its
		// end follows the finished turn by itself, and one the user scrolled
		// up keeps the line being read.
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
	case "", "started", "done":
		// The transcript already shows ordinary turn progress.
		return ""
	case "queued":
		return "已排队，本轮结束后运行"
	case "steered":
		return "已加入本轮"
	default:
		return mode
	}
}

// onMain applies state changes on the thread that owns the state. With a
// window that thread is mygo's loop, which runs fn at its next step. Without
// one, as in tests, the state belongs to the goroutine that created the app:
// work started with go posts its update for that goroutine to apply at its
// next frame or wait, so the owner always reads its own writes.
func (a *App) onMain(fn func()) {
	if a.win != nil {
		a.win.Update(fn)
		return
	}
	if goroutineID() != a.mainGID {
		a.queueMain(fn)
		return
	}
	a.drainMain()
	fn()
}

// queueMain holds fn for the owner goroutine.
func (a *App) queueMain(fn func()) {
	a.pendingMainMu.Lock()
	a.pendingMain = append(a.pendingMain, fn)
	a.pendingMainMu.Unlock()
}

// drainMain applies the updates posted from other goroutines. Only the owner
// calls it, so the updates run in the order they were posted and never beside
// a read of the state. It reports whether it applied any, since applying one
// may start more work to wait for.
func (a *App) drainMain() bool {
	applied := false
	for {
		a.pendingMainMu.Lock()
		fns := a.pendingMain
		a.pendingMain = nil
		a.pendingMainMu.Unlock()
		if len(fns) == 0 {
			return applied
		}
		applied = true
		for _, fn := range fns {
			fn()
		}
	}
}

// background runs work that may block. The goroutine exists so a window keeps
// painting; without one there is no loop to protect, so the work runs inline and a
// test sees its result as soon as the call returns.
func (a *App) background(fn func()) {
	if a.win == nil {
		fn()
		return
	}
	go fn()
}
