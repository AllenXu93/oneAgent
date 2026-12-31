package view

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// shellSession is a conversation this window is starting. The row and the
// first message show as soon as the send leaves the composer, so the window
// stays usable while the agent starts; the source's own row replaces it once
// the session exists.
type shellSession struct {
	Key     string
	Session model.Session
	// NC is what the new-chat window asked for, kept so a failure can put the
	// message back where it can be sent again.
	NC   *newChatState
	Text string
	// Prompt is the message as it goes to the engine, with the attachment
	// lines. Images are the pictures that travel beside it.
	Prompt      string
	Images      []string
	Attachments []string
	// RequestID is what the send carried, so the real transcript can name the
	// message when its source records the request.
	RequestID string
	At        time.Time
}

// detail draws the shell as a conversation whose first message is on its way.
func (sh *shellSession) detail() *model.Detail {
	return &model.Detail{
		Session: sh.Session,
		Turns: []*model.Turn{{
			ID: sh.Key, Key: sh.Key, Started: sh.At,
			Blocks: []*model.Block{{
				Kind: model.BlockUser, Time: sh.At, Streaming: true,
				Text:      engine.MessageWithImages(sh.Prompt, sh.Images),
				SendState: "正在创建…",
			}},
		}},
	}
}

// shellAt returns the session this window is still starting under key.
func (a *App) shellAt(key string) *shellSession {
	for _, sh := range a.shells {
		if sh.Key == key {
			return sh
		}
	}
	return nil
}

// withShells keeps the sessions this window is still starting at the front of
// the list: the store has no row for them until the first message is written.
func (a *App) withShells(rows []model.Session) []model.Session {
	if len(a.shells) == 0 {
		return rows
	}
	out := make([]model.Session, 0, len(rows)+len(a.shells))
	for _, sh := range a.shells {
		out = append(out, sh.Session)
	}
	return append(out, rows...)
}

func (a *App) removeShell(sh *shellSession) {
	kept := a.shells[:0]
	for _, s := range a.shells {
		if s != sh {
			kept = append(kept, s)
		}
	}
	a.shells = kept
	rows := a.sessions[:0]
	for _, s := range a.sessions {
		if s.Key != sh.Key {
			rows = append(rows, s)
		}
	}
	a.sessions = rows
	a.sessionsRev++
	a.syncIsland()
}

// startSessionShell shows the new conversation before the source has it and
// starts the session in the background. The first message is already in the
// pane, so the window does not wait on the agent to become usable.
func (a *App) startSessionShell(nc *newChatState, info source.EngineInfo, text, prompt string,
	images []string, req source.NewSessionRequest) {
	now := time.Now()
	a.shellSeq++
	title := oneLine(text, 60)
	if title == "" {
		title = "新对话"
	}
	dir := req.Dir
	if dir == "" {
		dir = nc.workspacePath
	}
	// The temporary row is routed the same way as the session it becomes:
	// a non-empty machine means a remote launch, even before the source has
	// uploaded the real row. Without Remote, the row's own actions and menus
	// would treat the remote directory as local.
	machine := strings.TrimSpace(req.Machine)
	if machine == "" {
		machine = strings.TrimSpace(nc.Machine)
	}
	remote := machine != ""
	key := shKey(a.shellSeq)
	sh := &shellSession{
		Key: key,
		Session: model.Session{
			Key: key, Engine: info.ID, CWD: dir, Workspace: req.Workspace,
			Machine: machine, Remote: remote, Model: nc.Model, Effort: nc.Effort,
			Title: title, Status: "in_progress", Active: true, Started: now, Updated: now,
		},
		NC: nc, Text: text, Prompt: prompt, Images: images,
		Attachments: append([]string(nil), nc.Attachments...), RequestID: req.RequestID, At: now,
	}
	a.shells = append(a.shells, sh)
	a.sessions = append([]model.Session{sh.Session}, a.sessions...)
	a.sessionsRev++
	a.syncIsland()
	nc.sending = true
	a.selectShell(sh)
	// The composer stays readable, but one message at a time: the session it
	// would send to does not exist yet.
	a.inflight[sh.Key] = true
	a.sending[sh.Key] = true
	if a.win != nil {
		a.win.Invalidate()
	}

	fork := nc.forkKey != ""
	req.PromptSuggestions = !fork && a.wantSuggestion(sh.Session, text)
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		var result source.SendResult
		var err error
		failure := "创建 session 失败: "
		if fork {
			result, err = a.src.Fork(ctx, nc.forkKey, nc.forkAt.Target, text)
			failure = "分支失败: "
		} else {
			result, err = a.src.NewSession(ctx, req)
		}
		if err != nil {
			message := failure + err.Error()
			if errors.Is(err, store.ErrSendUnknown) && !fork {
				message = "未能确认新会话是否创建，请先查看会话列表，避免重复创建。"
			}
			a.onMain(func() { a.failShell(sh, message) })
			return
		}
		var speedErr error
		prefs, hasSpeedPrefs := a.src.(sessionSpeedPrefs)
		speedPending := hasSpeedPrefs && req.ServiceTier != "" && result.Key == "" && req.Machine != "" && result.ManagedID != ""
		if speedPending {
			// The inventory migrates this preference when the native row appears.
			speedErr = prefs.SetSessionSpeed(source.PendingRemoteSpeedKey(req.Machine, result.ManagedID), req.ServiceTier)
		}
		sessions, listErr := a.src.List(context.Background())
		key := result.Key
		if key == "" || !containsSession(sessions, key) {
			// A remote start may return before its row is uploaded, and its
			// native ID may still be unknown. The managed ID is the one field
			// both sides know, so it finds the row once the upload lands.
			if result.ManagedID != "" {
				for _, s := range sessions {
					if s.ManagedID == result.ManagedID && (req.Machine == "" || s.Machine == req.Machine) {
						key = s.Key
						break
					}
				}
			}
		}
		var events []engine.Event
		var evErr error
		if key != "" {
			events, evErr = a.src.Events(ctx, key)
		}
		a.onMain(func() {
			if hasSpeedPrefs && req.ServiceTier != "" && key != "" && (!speedPending || speedErr != nil) {
				speedErr = prefs.SetSessionSpeed(key, req.ServiceTier)
			}
			selected := a.selected == sh.Key
			a.finishShell(sh, result, key, sessions, listErr, events, evErr)
			if selected && req.PromptSuggestions {
				a.followSuggestion(key, result.TurnID)
			}
			if speedErr != nil && selected {
				a.sendErr = "保存会话速度失败：" + speedErr.Error()
			}
		})
		if key != "" {
			a.watch(key)
		}
	}()
}

// shKey names a shell before the source has an ID for the session.
func shKey(seq int) string { return fmt.Sprintf("shell:%d", seq) }

// selectShell opens a shell in the pane, whether it was just started or the
// user clicked back to its row.
func (a *App) selectShell(sh *shellSession) {
	if a.selected != "" && a.selected != sh.Key {
		a.clearTurnResults()
	}
	// A recipient switch can leave the composer showing a draft that still
	// belongs to the session it was written in. Save it under that real owner
	// before the shell opens so it neither moves to the session selected in
	// the meantime nor overwrites that session's own saved draft.
	if owner := a.composerDraftKey(); owner != "" && owner != sh.Key {
		a.drafts[owner] = a.draft
		a.attachmentDrafts[owner] = a.attachments
		a.quoteDrafts[owner] = a.quotes
	}
	a.reviews.draftOwner = ""
	// A shell is a new, independent conversation: an overview still belonging
	// to a task recipient must not stay on screen once this one is selected.
	a.reviews.overview = store.Ref{}
	a.reviews.histories = nil
	a.reviews.create = nil
	a.leaveNewChat()
	a.settings = nil
	a.assistant = nil
	a.recap = nil
	a.slash = slashState{}
	a.quota = nil
	a.completions.target = source.TurnCompletion{}
	a.completions.rendered = nil
	if a.selected != sh.Key {
		a.parkChat()
	}
	a.selected = sh.Key
	a.setSelected(sh.Key)
	a.detail = sh.detail()
	a.detailErr = ""
	a.detailLoading = false
	a.sendErr = ""
	a.receipt = ""
	a.draft = a.drafts[sh.Key]
	a.attachments = append([]string(nil), a.attachmentDrafts[sh.Key]...)
	a.quotes = append([]draftQuote(nil), a.quoteDrafts[sh.Key]...)
	a.modelChoice = sh.Session.Model
	a.sessionModel = sh.Session.Model
	if a.modelChoice == "" {
		a.modelChoice = "默认"
	}
	a.effortChoice = sh.Session.Effort
	a.sessionEffort = sh.Session.Effort
	if a.effortChoice == "" {
		a.effortChoice = "默认"
	}
	a.chat.FollowEnd = true
	a.scrollToLast = true
	a.stopConversationFeed()
	if a.win != nil {
		a.win.Invalidate()
	}
}

// finishShell replaces the shell with the session the source started. The
// user stays on it if that is where they are; navigating away in the meantime
// is respected.
func (a *App) finishShell(sh *shellSession, result source.SendResult, key string,
	sessions []model.Session, listErr error, events []engine.Event, evErr error) {
	delete(a.inflight, sh.Key)
	delete(a.sending, sh.Key)
	a.removeShell(sh)
	if listErr == nil {
		a.setSessions(sessions)
		a.setListErr("", "")
		a.status = a.src.Status()
	}
	if sh.NC != nil {
		sh.NC.sending = false
	}
	if key == "" {
		// The remote row has not reached the list yet; the regular poll will
		// bring it in. Keep whatever was selected before.
		if a.selected == sh.Key {
			a.selected = ""
			a.setSelected("")
			a.detail = nil
			a.detailErr = ""
		}
		if a.win != nil {
			a.win.Invalidate()
		}
		return
	}
	a.sending[key] = true
	if sh.NC != nil && sh.NC.follow {
		// /new-and-watch asks for the row to stay at hand after the turn ends.
		a.setFollowed(key, true)
	}
	if a.selected != sh.Key {
		if a.win != nil {
			a.win.Invalidate()
		}
		return
	}
	a.tabSelected(key)
	a.selected = key
	a.setSelected(key)
	a.detailErr = ""
	a.sendErr = ""
	a.receipt = ""
	a.draft = ""
	a.attachments = nil
	a.resetComposer(key)
	// Keep the first message on screen until the transcript holds it; the
	// read below removes it as soon as the events show the message.
	a.echo[key] = echoMessage{
		Text: sh.Prompt, Images: sh.Images, At: sh.At,
		Accepted: true, TurnID: result.TurnID, RequestID: sh.RequestID,
	}
	if s, ok := a.session(key); ok {
		if evErr == nil {
			a.applyEvents(s, events)
		} else {
			a.applyEvents(s, nil)
		}
		a.sessionModel, a.sessionEffort = s.Model, s.Effort
		a.modelChoice, a.effortChoice = s.Model, s.Effort
		if a.modelChoice == "" {
			a.modelChoice = "默认"
		}
		if a.effortChoice == "" {
			a.effortChoice = "默认"
		}
	} else {
		// The row has not reached the list yet; the feed fills the pane in.
		a.detail = nil
		a.detailLoading = true
	}
	a.chat.FollowEnd = true
	a.scrollToLast = true
	if a.win != nil {
		a.win.Invalidate()
	}
}

// failShell puts the message back in the new-chat window so it can be sent
// again. The session never existed, so nothing is left in the list.
func (a *App) failShell(sh *shellSession, text string) {
	delete(a.inflight, sh.Key)
	delete(a.sending, sh.Key)
	a.removeShell(sh)
	nc := sh.NC
	if nc == nil {
		if a.win != nil {
			a.win.Invalidate()
		}
		return
	}
	nc.sending = false
	nc.Err = text
	nc.Draft = sh.Text
	nc.Attachments = append([]string(nil), sh.Attachments...)
	selected := a.selected == sh.Key
	if selected {
		a.selected = ""
		a.setSelected("")
		a.detail = nil
		a.detailErr = ""
	}
	if selected && a.newChat == nil && a.assistant == nil && a.recap == nil {
		a.newChat = nc
		a.syncNewChat(nc)
	} else {
		a.newDrafts = append(a.newDrafts, nc)
	}
	if a.win != nil {
		a.win.Invalidate()
	}
}
