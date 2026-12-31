package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/internal/testwait"
)

// CodexQueueAttempt is saved before submitting a message to another writer.
// On takeover, only read back the queue and history. An unanswered add may
// have committed, and Codex does not deduplicate adds by client message ID.
type CodexQueueAttempt struct {
	PreviousTurn string `json:"previous_turn,omitempty"`
	SubmissionID string `json:"submission_id,omitempty"`
	NativeTurnID string `json:"native_turn_id,omitempty"`
}

type codexQueue struct {
	rpc           *rpcConn
	threadID      string
	clientID      string
	completedTurn string
}

type codexQueuedSubmission struct {
	ID       string `json:"id"`
	ClientID string `json:"clientUserMessageId"`
}

type codexQueueTurn struct {
	ID          string            `json:"id"`
	Status      string            `json:"status"`
	CompletedAt *int64            `json:"completedAt"`
	Items       []json.RawMessage `json:"items"`
	Error       *struct {
		Message string `json:"message"`
	} `json:"error"`
}

const codexQueueRPCWait = 8 * time.Second

const CodexQueueUnconfirmed = "暂时无法确认 Codex 队列或原会话中的消息状态，请在原会话核对。"

func CodexClientMessageID(turnID string) string {
	return "oneagent-" + turnID
}

// StartCodexQueue hands off to the native writer without resuming or starting
// a turn on this connection. Only call it after a confirmed writer conflict,
// or with a saved attempt to observe a prior submission.
func StartCodexQueue(ctx context.Context, req Request, sink Sink, messageID string, attempt *CodexQueueAttempt, save func(CodexQueueAttempt) error) (*Turn, error) {
	req, err := resolveBin(codexDriver{}, req)
	if err != nil {
		return nil, err
	}
	req.Dir, req.Adopt = "", nil
	sink = sink.withDefaults()

	var draft *codexQueueDraft
	if req.PromptSuggestions && attempt == nil {
		draft = &codexQueueDraft{answer: &codexTurn{sink: Sink{}.withDefaults(), started: make(chan struct{}), done: make(chan struct{})}}
	}
	// Keep this connection alive briefly on cancellation so a pending message
	// can be removed. It owns no native writer and exits on EOF.
	rpc, err := startRPC(context.WithoutCancel(ctx), "codex app-server", jsonRPC, req, sink,
		[]string{"app-server", "--listen", "stdio://"}, rpcHandlers{
			notify: func(method string, params, raw json.RawMessage) {
				if draft != nil && (method == "item/completed" || method == "turn/completed") {
					draft.answer.notify(codexNotification{method, params, raw})
				}
			},
			request: func(string) {},
		})
	if err != nil {
		return nil, err
	}
	closeRPC := closeHeld(rpc.stdin, rpc.proc)
	launchCtx, cancel := context.WithTimeout(ctx, codexQueueRPCWait)
	defer cancel()
	if err := initializeCodex(launchCtx, rpc, true); err != nil {
		closeRPC()
		return nil, err
	}

	queue := codexQueue{rpc: rpc, threadID: req.Resume, clientID: CodexClientMessageID(messageID)}
	var submission codexQueuedSubmission
	if attempt == nil {
		var starting CodexQueueAttempt
		if err := queue.eachTurn(launchCtx, 1, func(turn codexQueueTurn) bool {
			starting.PreviousTurn = turn.ID
			return true
		}); err != nil {
			closeRPC()
			return nil, err
		}
		if err := launchCtx.Err(); err != nil {
			closeRPC()
			return nil, err
		}
		if err := save(starting); err != nil {
			closeRPC()
			return nil, err
		}
		attempt = &starting
		var response struct {
			Submission codexQueuedSubmission `json:"queuedSubmission"`
		}
		queuedPrompt := WrapTaskContext(req.Prompt, req.RuntimeContext)
		err := queue.call(launchCtx, "thread/queue/add", map[string]any{
			"input": codexInput(queuedPrompt, req.Images), "clientUserMessageId": queue.clientID,
		}, &response)
		var rejected *rpcError
		if errors.Is(err, ErrUnsupported) || errors.As(err, &rejected) && rejected.Code == -32600 {
			closeRPC()
			return nil, err
		}
		if response.Submission.ClientID == queue.clientID {
			submission = response.Submission
		}
		// A broken transport or an unexpected response leaves delivery
		// uncertain. Continue with readback and never submit a second time.
	}

	done := make(chan Result, 1)
	turn := &Turn{Done: done}
	if draft != nil {
		draft.queue, draft.closeRPC = &queue, closeRPC
		turn.Suggestion = draft
	}
	go func() {
		result := queue.follow(ctx, sink, *attempt, submission, save)
		if draft != nil {
			draft.user, _, _, _ = DecodePrompt("codex", req.Prompt, nil, nil)
			draft.reply = result.Output
		} else {
			closeRPC()
		}
		done <- result
	}()
	return turn, nil
}

func (q codexQueue) call(ctx context.Context, method string, params map[string]any, response any) error {
	params["threadId"] = q.threadID
	err := q.rpc.call(ctx, method, params, response)
	if err == nil {
		return nil
	}
	var rpcErr *rpcError
	if errors.As(err, &rpcErr) && (rpcErr.Code == -32601 ||
		rpcErr.Code == -32600 && (strings.Contains(rpcErr.Message, "unknown variant `"+method+"`") ||
			strings.Contains(rpcErr.Message, method+" requires experimentalApi"))) {
		return fmt.Errorf("%s: %w: %w", method, ErrUnsupported, err)
	}
	return fmt.Errorf("%s: %w", method, err)
}

func (q codexQueue) eachTurn(ctx context.Context, limit int, visit func(codexQueueTurn) bool) error {
	var cursor string
	for {
		params := map[string]any{"itemsView": "full", "limit": limit, "sortDirection": "desc"}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var page struct {
			Data       []codexQueueTurn `json:"data"`
			NextCursor string           `json:"nextCursor"`
		}
		if err := q.call(ctx, "thread/turns/list", params, &page); err != nil {
			return err
		}
		for _, turn := range page.Data {
			if visit(turn) {
				return nil
			}
		}
		if page.NextCursor == "" || page.NextCursor == cursor {
			return nil
		}
		cursor = page.NextCursor
	}
}

func (q codexQueue) pending(ctx context.Context) (codexQueuedSubmission, error) {
	// Codex caps the queue at 100 submissions. Continue following the cursor
	// if a server returns a smaller page.
	var cursor string
	for {
		params := map[string]any{"limit": 100}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var page struct {
			Data       []codexQueuedSubmission `json:"data"`
			NextCursor string                  `json:"nextCursor"`
		}
		if err := q.call(ctx, "thread/queue/list", params, &page); err != nil {
			return codexQueuedSubmission{}, err
		}
		for _, submission := range page.Data {
			if submission.ClientID == q.clientID {
				return submission, nil
			}
		}
		if page.NextCursor == "" || page.NextCursor == cursor {
			return codexQueuedSubmission{}, nil
		}
		cursor = page.NextCursor
	}
}

func (q codexQueue) observed(ctx context.Context, before, nativeTurn string) (codexQueueTurn, error) {
	var found codexQueueTurn
	err := q.eachTurn(ctx, 8, func(turn codexQueueTurn) bool {
		if turn.ID == before {
			return true
		}
		if nativeTurn != "" {
			if turn.ID == nativeTurn {
				found = turn
				return true
			}
			return false
		}
		for _, raw := range turn.Items {
			var item struct {
				Type     string `json:"type"`
				ClientID string `json:"clientId"`
			}
			if json.Unmarshal(raw, &item) == nil && item.Type == "userMessage" && item.ClientID == q.clientID {
				found = turn
				return true
			}
		}
		return false
	})
	return found, err
}

func (q *codexQueue) follow(ctx context.Context, sink Sink, attempt CodexQueueAttempt, receipt codexQueuedSubmission, save func(CodexQueueAttempt) error) Result {
	interval := testwait.Period(2 * time.Second)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	reported := false
	reportQueued := func() {
		if !reported {
			reported = true
			sink.Event(Event{Type: TypeNotice, Kind: NoticeWriterBusy, Text: "已加入 Codex 队列，等待原会话执行。将沿用原会话的设置。"})
		}
	}
	accepted := codexQueuedSubmission{ID: attempt.SubmissionID}
	rememberReceipt := func(pending codexQueuedSubmission) {
		accepted = pending
		if attempt.SubmissionID != pending.ID && save != nil {
			state := attempt
			state.SubmissionID = pending.ID
			if save(state) == nil {
				attempt = state
			}
		}
		reportQueued()
	}
	if receipt.ID != "" {
		rememberReceipt(receipt)
	} else if accepted.ID != "" {
		reportQueued()
	}

	observedTurn := &codexTurn{threadID: q.threadID, turnID: attempt.NativeTurnID, sink: sink}
	reportedStart := false
	nextItem := 0
	var missingSince time.Time
	for ctx.Err() == nil {
		readCtx, cancel := context.WithTimeout(ctx, codexQueueRPCWait)
		var turn codexQueueTurn
		var pending codexQueuedSubmission
		var queueErr, historyErr error
		if observedTurn.turnID == "" {
			pending, queueErr = q.pending(readCtx)
		}
		if pending.ID == "" {
			turn, historyErr = q.observed(readCtx, attempt.PreviousTurn, observedTurn.turnID)
		}
		cancel()
		switch {
		case turn.ID != "":
			reportQueued()
			if observedTurn.turnID == "" {
				observedTurn.turnID = turn.ID
				attempt.NativeTurnID = turn.ID
				if save != nil {
					// The in-memory observation is still valid if the worker cannot persist it.
					_ = save(attempt)
				}
			}
			if !reportedStart {
				reportedStart = true
				sink.Event(Event{Type: TypeNotice, Text: "Codex 已在原会话开始执行。"})
			}
			finished := turn.finished()
			nextItem = turn.replayItems(observedTurn, nextItem, finished)
			if finished {
				if turn.Status == "completed" {
					q.completedTurn = turn.ID
				}
				observedTurn.status = turn.Status
				if turn.Error != nil {
					observedTurn.failure = turn.Error.Message
				}
				return observedTurn.result(Request{}, nil)
			}
			missingSince = time.Time{}
		case pending.ID != "":
			rememberReceipt(pending)
			missingSince = time.Time{}
		default:
			// A receipt confirms acceptance once. After dequeuing, the history
			// may lag, but neither an old receipt nor repeated read errors
			// prove the submission is still being processed.
			grace := 5 * interval
			if accepted.ID != "" || observedTurn.turnID != "" || queueErr != nil || historyErr != nil {
				grace = 30 * interval
			}
			if missingSince.IsZero() {
				missingSince = time.Now()
			} else if time.Since(missingSince) >= grace {
				return Result{NativeID: q.threadID, Err: interrupted(CodexQueueUnconfirmed)}
			}
		}
		select {
		case <-q.rpc.proc.done:
			if ctx.Err() == nil {
				return Result{NativeID: q.threadID, Err: interrupted("与 Codex 的连接已断开，投递结果请在原会话核对。")}
			}
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	q.cancelPending(sink, observedTurn.turnID, accepted)
	return Result{NativeID: q.threadID, Err: ctx.Err()}
}

func (q codexQueue) cancelPending(sink Sink, nativeTurn string, accepted codexQueuedSubmission) {
	if nativeTurn == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if accepted.ID == "" {
			accepted, _ = q.pending(ctx)
		}
		if accepted.ID != "" {
			var response struct {
				Deleted bool `json:"deleted"`
			}
			err := q.call(ctx, "thread/queue/delete", map[string]any{"queuedSubmissionId": accepted.ID}, &response)
			if err == nil && response.Deleted {
				sink.Event(Event{Type: TypeNotice, Text: "已从 Codex 队列移除请求。"})
				return
			}
		}
	}
	sink.Event(Event{Type: TypeNotice, Text: "OneAgent 已停止跟踪。若 Codex 已开始执行，请在原会话停止。"})
}

func (turn codexQueueTurn) finished() bool {
	switch turn.Status {
	case "completed", "failed":
		return true
	case "interrupted", "cancelled":
		// A read-only App Server can label another writer's in-progress turn
		// interrupted. Require a persisted end before treating it as terminal.
		return turn.CompletedAt != nil
	default:
		return false
	}
}

// Publish the completed prefix of each native snapshot. The same prefix is
// replayed in the same order on worker takeover, where the journal skips
// events it already contains.
func (turn codexQueueTurn) replayItems(t *codexTurn, next int, finished bool) int {
	for ; next < len(turn.Items); next++ {
		item := turn.Items[next]
		if !finished {
			var state struct {
				Type        string `json:"type"`
				CompletedAt *int64 `json:"completedAtMs"`
			}
			if json.Unmarshal(item, &state) != nil || state.CompletedAt == nil && state.Type != "userMessage" {
				break
			}
		}
		params, _ := json.Marshal(map[string]any{"threadId": t.threadID, "turnId": t.turnID, "item": item})
		t.handle(codexNotification{method: "item/started", params: params})
		t.handle(codexNotification{method: "item/completed", params: params})
	}
	return next
}
