//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

var errWorkUnavailable = errors.New("local work recording is unavailable for this source")

func (d *daemon) serveWork(mux *http.ServeMux) {
	mux.HandleFunc("POST /work/report", func(w http.ResponseWriter, r *http.Request) {
		var req store.WorkRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 24<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil || decoder.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid work report", http.StatusBadRequest)
			return
		}
		out, err := d.reportWork(r.Context(), req)
		if err != nil {
			http.Error(w, "work report rejected or unavailable", http.StatusBadRequest)
			return
		}
		writeFleet(w, out, nil)
	})
	mux.HandleFunc("POST /work/list", func(w http.ResponseWriter, r *http.Request) {
		if d.work == nil {
			http.Error(w, "local work recording is unavailable", http.StatusServiceUnavailable)
			return
		}
		items, err := d.work.List(r.Context())
		if err != nil {
			http.Error(w, "local work items are unavailable", http.StatusServiceUnavailable)
			return
		}
		writeFleet(w, items, nil)
	})
}

func (d *daemon) workPath(path string, directory bool) bool {
	if !filepath.IsAbs(path) || d.cfg.Excluded(path) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || d.cfg.Excluded(resolved) {
		return false
	}
	info, err := os.Stat(resolved)
	if err != nil || (directory && !info.IsDir()) || (!directory && !info.Mode().IsRegular()) {
		return false
	}
	for _, root := range d.cfg.Work.Roots {
		if !filepath.IsAbs(root) {
			continue
		}
		base, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(base, resolved)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (d *daemon) workOutputs(req store.WorkRequest) bool {
	for _, output := range req.Report.Outputs {
		output = strings.TrimSpace(output)
		if strings.Contains(output, "://") {
			link, err := url.Parse(output)
			if err != nil || link.Scheme != "https" || link.Host == "" || link.User != nil {
				return false
			}
			continue
		}
		path := output
		if !filepath.IsAbs(path) {
			path = filepath.Join(req.CWD, path)
		}
		if d.cfg.Excluded(path) {
			return false
		}
		// A candidate may refer to an artifact that was renamed or has yet to
		// appear. Its nearest existing ancestor still has to be in scope.
		for {
			_, err := os.Lstat(path)
			if !errors.Is(err, os.ErrNotExist) {
				break
			}
			parent := filepath.Dir(path)
			if parent == path {
				return false
			}
			path = parent
		}
		if !d.workPath(path, true) && !d.workPath(path, false) {
			return false
		}
	}
	return true
}

func (d *daemon) reportWork(ctx context.Context, req store.WorkRequest) (store.WorkReceipt, error) {
	if d.work == nil || workitem.Validate(req.Report) != nil || !d.workPath(req.CWD, true) || !d.workOutputs(req) {
		return store.WorkReceipt{}, errWorkUnavailable
	}
	if req.Engine == "gemini" {
		return d.reportGeminiWork(ctx, req)
	}
	ref := store.Ref{Engine: req.Engine, NativeID: req.NativeID}
	if req.ManagedID != "" {
		run, err := d.sessions.Get(ctx, req.ManagedID)
		if err != nil || run.Archived || run.ForkedFrom != "" || run.ImportedFrom != "" || !d.workPath(run.CWD, true) ||
			(req.Engine != "" && run.Engine != req.Engine) ||
			(req.NativeID != "" && run.NativeID != "" && run.NativeID != req.NativeID) ||
			(run.Active != nil && workOptOut(run.Active.Prompt)) {
			return store.WorkReceipt{}, errWorkUnavailable
		}
		req.Engine = run.Engine
		ref.Engine = run.Engine
		if run.NativeID != "" {
			ref.NativeID = run.NativeID
		}
	}
	if !workEngine(ref.Engine) || ref.NativeID == "" && req.ManagedID == "" {
		return store.WorkReceipt{}, errWorkUnavailable
	}
	if ref.NativeID != "" {
		if err := d.checkWorkNativePrompt(ctx, ref); err != nil {
			return store.WorkReceipt{}, err
		}
	}
	out, err := d.work.Report(ctx, req)
	if err == nil {
		d.bus.PublishConversation(conversationRefKey(ref), req.ManagedID)
	}
	return out, err
}

func (d *daemon) checkWorkNativePrompt(ctx context.Context, ref store.Ref) error {
	row, err := d.db.GetSession(ctx, ref)
	if err != nil && !errors.Is(err, local.ErrSessionNotCollected) || err == nil && !d.workSource(row) {
		return errWorkUnavailable
	}
	progress, found, err := d.db.ProgressOf(ctx, local.Key{Engine: ref.Engine, NativeID: ref.NativeID})
	if err != nil || found && (progress.Excluded || progress.Meta.Forked || progress.Meta.ParentThreadID != "") {
		return errWorkUnavailable
	}
	prompts, err := d.db.WorkLatestPrompt(ctx, ref)
	if err != nil || len(prompts) != 0 && workOptOut(prompts[0].Event.Text) {
		return errWorkUnavailable
	}
	return nil
}

func workEngine(engine string) bool { return engine == "codex" || engine == "claude" }

func (d *daemon) workSource(row store.Session) bool {
	return workEngine(row.Engine) && !row.Archived && row.Owner == "" && row.Parent == "" &&
		row.ParentThreadID == "" && d.workPath(row.CWD, true)
}

var workOptOutPattern = regexp.MustCompile(`(?i)(只读|不留档|不要.{0,8}(记录|留档|写入|保存)|无需.{0,8}(记录|留档)|不允许.{0,8}(记录|留档|写入)|read[ -]?only|do not (?:record|log|save|write|modify)|don't (?:record|log|save|write|modify)|no (?:work reports?|logging|recording))`)

func workOptOut(prompt string) bool { return workOptOutPattern.MatchString(prompt) }

func workReceiptOutput(output, receipt string) bool {
	return workReceiptPayload(engine.WorkReportOutput(output), receipt)
}

func workReceiptPayload(output, receipt string) bool {
	decoder := json.NewDecoder(strings.NewReader(output))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	fields := make(map[string]string, 2)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || key != "state" && key != "receipt" {
			return false
		}
		if _, exists := fields[key]; exists {
			return false
		}
		var value string
		if err := decoder.Decode(&value); err != nil || value == "" {
			return false
		}
		fields[key] = value
	}
	token, err := decoder.Token()
	return err == nil && token == json.Delim('}') && decoder.Decode(new(any)) == io.EOF &&
		fields["state"] == "received" && fields["receipt"] == receipt && receipt != ""
}

func (d *daemon) runWork(ctx context.Context, started time.Time) {
	cursor, wake, unsub := d.bus.Subscribe()
	defer unsub()
	retry := time.NewTicker(30 * time.Second)
	defer retry.Stop()
	var geminiRetry <-chan time.Time
	d.reconcileWork(ctx, nil, true, started)
	for {
		select {
		case <-ctx.Done():
			return
		case <-retry.C:
			d.reconcileWork(ctx, nil, true, started)
		case <-geminiRetry:
			geminiRetry = nil
			d.reconcileWork(ctx, []string{geminiWorkRetryKey}, false, started)
		case <-wake:
			changes := d.bus.ChangesSince(cursor)
			cursor = changes.Next
			if len(changes.Keys) == 0 && !changes.Overflow {
				continue
			}
			if geminiRetry == nil && slices.ContainsFunc(changes.Keys, func(key string) bool {
				return strings.HasPrefix(key, geminiWorkWakePrefix)
			}) {
				geminiRetry = time.After(2 * time.Second)
			}
			d.reconcileWork(ctx, changes.Keys, changes.Overflow, started)
			if changes.Overflow {
				refs, err := d.db.WorkRecentlyCompletedRefs(ctx, started)
				if err != nil && ctx.Err() == nil {
					fmt.Fprintln(d.log, "local work evidence could not be aligned")
				}
				for _, ref := range refs {
					d.supplementWork(ctx, ref, started)
				}
			}
		}
	}
}

func (d *daemon) reconcileWork(ctx context.Context, keys []string, align bool, started time.Time) {
	pending, err := d.work.Pending(ctx)
	if err != nil {
		if ctx.Err() == nil {
			fmt.Fprintln(d.log, "local work reconciliation unavailable")
		}
		return
	}
	for _, item := range pending {
		d.matchWorkReceipt(ctx, item, keys, align)
	}
	for _, key := range keys {
		ref, err := store.ParseLocalRef(key)
		if err == nil && workEngine(ref.Engine) {
			d.supplementWork(ctx, ref, started)
		}
	}
}

func (d *daemon) workNative(ctx context.Context, ref store.Ref) (store.Session, bool) {
	row, err := d.db.GetSession(ctx, ref)
	if err != nil || !d.workSource(row) {
		return row, false
	}
	progress, found, err := d.db.ProgressOf(ctx, local.Key{Engine: ref.Engine, NativeID: ref.NativeID})
	return row, err == nil && found && !progress.Excluded && !progress.Missing && !progress.Meta.Forked
}

func (d *daemon) matchWorkReceipt(ctx context.Context, item store.WorkPending, keys []string, align bool) {
	if item.Engine == "gemini" {
		d.matchGeminiWork(ctx, item, keys, align)
		return
	}
	ref := store.Ref{Engine: item.Engine, NativeID: item.NativeID}
	if item.ManagedID != "" {
		run, err := d.sessions.Get(ctx, item.ManagedID)
		if err != nil || run.Engine != item.Engine || run.NativeID == "" ||
			item.NativeID != "" && item.NativeID != run.NativeID {
			return
		}
		ref.NativeID = run.NativeID
	}
	if !align && !slices.Contains(keys, conversationRefKey(ref)) && !slices.Contains(keys, item.ManagedID) {
		return
	}
	if _, ok := d.workNative(ctx, ref); !ok {
		return
	}
	// Source events are recorded a little before a report starts and immediately
	// after it exits. Restrict evidence to this receipt's lifetime.
	since := item.CreatedAt.Add(-5 * time.Minute)
	results, err := d.db.WorkReceiptEvents(ctx, ref, item.Receipt, since)
	if err != nil || len(results) != 1 {
		return
	}
	result := results[0].Event
	if result.CallID == "" || result.IsError || result.Time.Before(item.CreatedAt.Add(-2*time.Second)) {
		return
	}
	pair, err := d.db.WorkCallEvents(ctx, ref, result.CallID, since)
	if err != nil || len(pair) != 2 || pair[0].Event.Type != engine.TypeToolUse ||
		pair[1].Offset != results[0].Offset || pair[1].Index != results[0].Index ||
		result.Time.Before(pair[0].Event.Time) ||
		!workReceiptPayload(engine.WorkReportResultOutput(pair[0].Event, result.Output), item.Receipt) {
		return
	}
	c, err := d.workConversation(ctx, ref, item.ManagedID)
	if err != nil {
		return
	}
	paired, err := d.workCanonicalPair(ctx, c.ID, pair[0], pair[1])
	if err != nil {
		return
	}
	recoverWorker := paired.TurnID == "" && ref.Engine == "codex"
	if recoverWorker {
		paired, err = d.workCanonicalWorkerReceipt(ctx, c.ID, pair[0], pair[1], item.Receipt)
	}
	if err != nil || paired.TurnID == "" || paired.CallID == "" {
		return
	}
	turn, _, err := d.db.ConversationTurn(ctx, c.ID, paired.TurnID)
	if err != nil {
		return
	}
	if recoverWorker && !d.workWorkerReceiptAllowed(ctx, c, pair[0], pair[1], paired, turn) {
		return
	}
	for _, entry := range turn {
		if entry.Event.Type == engine.TypeUser && !entry.Event.Imported && workOptOut(entry.Event.Text) {
			if err := d.work.Discard(ctx, item.Receipt); err != nil && ctx.Err() == nil {
				fmt.Fprintln(d.log, "local work receipt could not be discarded")
			}
			return
		}
	}
	if !workTurnAllowed(turn) {
		return
	}
	if item.ManagedID != "" {
		ownsTurn, err := d.db.WorkManagedTurn(ctx, c.ID, paired.TurnID, item.ManagedID)
		if err != nil || !ownsTurn {
			return
		}
	}
	err = d.work.Match(ctx, store.WorkMatch{Receipt: item.Receipt, Engine: ref.Engine, NativeID: ref.NativeID,
		ManagedID: item.ManagedID, ConversationID: c.ID, TurnID: paired.TurnID, CallID: paired.CallID, ObservedAt: result.Time})
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(d.log, "local work receipt could not be reconciled")
	}
}

func (d *daemon) workCanonicalWorkerReceipt(ctx context.Context, conversation string, call, result store.Event, receipt string) (engine.Event, error) {
	callID, err := nativeObservationIdentity(call)
	if err != nil {
		return engine.Event{}, err
	}
	resultID, err := nativeObservationIdentity(result)
	if err != nil {
		return engine.Event{}, err
	}
	paired, err := d.db.WorkCanonicalWorkerReceipt(ctx, conversation, callID, resultID, receipt)
	if err != nil || paired.Imported || paired.IsError || !workReceiptOutput(paired.Output, receipt) {
		return engine.Event{}, err
	}
	return paired, nil
}

func (d *daemon) workWorkerReceiptAllowed(ctx context.Context, c session.Conversation, call, result store.Event, paired engine.Event, turn []local.CursorEvent) bool {
	// Worker and rollout call IDs differ in Code Mode. Require the exact native
	// user observation that began this worker turn, in addition to its receipt.
	prompts, err := d.db.WorkReceiptPrompt(ctx, c.Ref, result)
	if err != nil || len(prompts) != 1 {
		return false
	}
	prompt := prompts[0]
	if prompt.Offset > call.Offset || prompt.Offset == call.Offset && prompt.Index >= call.Index {
		return false
	}
	promptID, err := nativeObservationIdentity(prompt)
	if err != nil {
		return false
	}
	anchor, err := d.db.WorkCanonicalEvent(ctx, c.ID, promptID)
	if err != nil || anchor.Type != engine.TypeUser || anchor.Imported || anchor.TurnID != paired.TurnID ||
		anchor.Text != prompt.Event.Text || strings.TrimSpace(anchor.Text) == "" {
		return false
	}
	var workerCall engine.Event
	for _, entry := range turn {
		event := entry.Event
		if event.Type == engine.TypeToolUse && event.CallID == paired.CallID {
			if workerCall.CallID != "" {
				return false
			}
			workerCall = event
		}
	}
	return !workerCall.Imported && anchor.Position < workerCall.Position && workerCall.Position < paired.Position &&
		engine.WorkReportWorkerCommandMatches(call.Event, workerCall)
}

func (d *daemon) workConversation(ctx context.Context, ref store.Ref, managedID string) (session.Conversation, error) {
	c, _, err := d.conversations.snapshot(ctx, conversationRefKey(ref), true)
	if err != nil || c.Ref.Engine != ref.Engine || c.Ref.NativeID != ref.NativeID {
		return c, errWorkUnavailable
	}
	found := managedID == ""
	for _, run := range c.Managed {
		if run.Archived || run.ForkedFrom != "" || run.ImportedFrom != "" || !d.workPath(run.CWD, true) {
			return c, errWorkUnavailable
		}
		found = found || run.ID == managedID
	}
	if !found {
		return c, errWorkUnavailable
	}
	return c, nil
}

func workTurnAllowed(events []local.CursorEvent) bool {
	user := false
	for _, row := range events {
		event := row.Event
		if event.Type == engine.TypeUser {
			if event.Imported || workOptOut(event.Text) {
				return false
			}
			user = user || strings.TrimSpace(event.Text) != ""
		}
	}
	return user
}

// Supplement only a fresh, completed turn with an explicit request to create or
// edit something and one structured successful file-write result.
func (d *daemon) supplementWork(ctx context.Context, ref store.Ref, started time.Time) {
	row, ok := d.workNative(ctx, ref)
	if !ok || row.State != engine.StateDone {
		return
	}
	recent, err := d.db.WorkRecentEvents(ctx, ref, started)
	if err != nil {
		return
	}
	seen := make(map[string]bool)
	for i, result := range recent {
		e := result.Event
		if e.Type != engine.TypeToolResult || e.IsError || e.CallID == "" {
			continue
		}
		for _, prior := range recent[i+1:] {
			call := prior.Event
			if call.Type == engine.TypeToolUse && call.CallID == e.CallID {
				d.supplementWorkWrite(ctx, row, prior, result, seen)
				break
			}
		}
	}
}

var workCreateIntent = regexp.MustCompile(`(?i)^(?:(?:请|帮我|麻烦你|请你)[，, ]*)?(?:在[^\n]{1,60}?)?(?:新建|创建|新增|编写|写个|写一个|写一份|生成|修改|编辑|更新|实现|修复)|^(?:please\s+)?(?:write|create|implement|fix|edit|update)\s+`)

func (d *daemon) supplementWorkWrite(ctx context.Context, row store.Session, call, result store.Event, seen map[string]bool) {
	if len(engine.WorkWrittenPaths(call.Event, result.Event)) != 1 {
		return
	}
	c, err := d.workConversation(ctx, row.Ref, "")
	if err != nil {
		return
	}
	paired, err := d.workCanonicalPair(ctx, c.ID, call, result)
	if err != nil || paired.TurnID == "" || paired.CallID == "" || seen[paired.TurnID] {
		return
	}
	seen[paired.TurnID] = true
	events, _, err := d.db.ConversationTurn(ctx, c.ID, paired.TurnID)
	if err != nil || !workTurnAllowed(events) {
		return
	}
	var prompt, abs string
	var final, absoluteWrite bool
	calls := make(map[string]engine.Event)
	for _, event := range events {
		e := event.Event
		switch e.Type {
		case engine.TypeUser:
			if prompt != "" {
				return
			}
			prompt = strings.TrimSpace(e.Text)
		case engine.TypeToolUse:
			if e.CallID != "" && !e.Imported {
				calls[e.CallID] = e
			}
		case engine.TypeToolResult:
			if e.IsError || e.Imported {
				continue
			}
			for _, path := range engine.WorkWrittenPaths(calls[e.CallID], e) {
				if !filepath.IsAbs(path) {
					path = filepath.Join(row.CWD, path)
				} else {
					absoluteWrite = true
					path = filepath.Clean(path)
				}
				if abs != "" && abs != path {
					return
				}
				abs = path
			}
		case engine.TypeAssistant:
			final = final || e.Position > paired.Position && !e.Imported && strings.TrimSpace(e.Text) != ""
		case engine.TypeError:
			return
		}
	}
	if !final || !workCreateIntent.MatchString(prompt) || !d.workPath(abs, false) {
		return
	}
	rel, err := filepath.Rel(row.CWD, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return
	}
	// A relative tool result is usable as a report lead. A tool-supplied
	// absolute path is required to associate a registered file.
	output := rel
	if absoluteWrite {
		output = abs
	}
	req := store.WorkRequest{RequestID: "work-auto-" + store.MessageIdentity(c.ID+"/"+paired.TurnID),
		Engine: row.Engine, NativeID: row.NativeID, CWD: row.CWD,
		Report: store.WorkReport{Goal: "交付 " + rel, Progress: "采集到成功的文件写入结果", Outputs: []string{output}}}
	err = d.work.Supplement(ctx, req, store.WorkMatch{Engine: row.Engine, NativeID: row.NativeID,
		ConversationID: c.ID, TurnID: paired.TurnID, CallID: paired.CallID, ObservedAt: paired.Time})
	if err != nil && !errors.Is(err, store.ErrWorkConflict) && ctx.Err() == nil {
		fmt.Fprintln(d.log, "local work evidence could not be reconciled")
	}
}

func (d *daemon) workCanonicalPair(ctx context.Context, conversation string, call, result store.Event) (engine.Event, error) {
	callID, err := nativeObservationIdentity(call)
	if err != nil {
		return engine.Event{}, err
	}
	resultID, err := nativeObservationIdentity(result)
	if err != nil {
		return engine.Event{}, err
	}
	return d.db.WorkCanonicalPair(ctx, conversation, callID, resultID)
}
