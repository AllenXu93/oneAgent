//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/AllenXu93/oneAgent/pkg/memory"
	"github.com/AllenXu93/oneAgent/store"
)

func (d *daemon) serveConversations(ctx context.Context, service *Conversations, fleetService *Fleet, firstCollect <-chan struct{}, shutdown func()) (func(), error) {
	path, err := d.sessions.DaemonSocket()
	if err != nil {
		return nil, err
	}
	// start holds daemon.lock, so any existing socket is from a dead daemon.
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /settings/memory", func(w http.ResponseWriter, r *http.Request) {
		var p memory.Action
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := memory.Manage(r.Context(), d.sessions.Root(), p)
		writeFleet(w, out, err)
	})
	d.serveWork(mux)
	d.serveWorkFiles(mux)
	fleetService.serveTurnResults(mux)
	mux.HandleFunc("GET /fleet/terminal", fleetService.serveTerminal)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /shutdown", func(w http.ResponseWriter, _ *http.Request) {
		// Answer first: the caller waits for the state directory's lock to be
		// released, and the response must survive the daemon's own shutdown.
		w.WriteHeader(http.StatusNoContent)
		_ = http.NewResponseController(w).Flush()
		shutdown()
	})
	mux.HandleFunc("POST /session/listen", func(w http.ResponseWriter, r *http.Request) {
		var p SessionListen
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := d.listenSession(r.Context(), p)
		writeFleet(w, out, err)
	})
	mux.HandleFunc("POST /conversation/read", func(w http.ResponseWriter, r *http.Request) {
		var p ConversationRead
		if !decodeRequest(w, r, &p) {
			return
		}
		t, err := service.Read(r.Context(), p)
		if err != nil && store.IsLocalRef(p.ID) {
			select {
			case <-firstCollect:
				t, err = service.Read(r.Context(), p)
			case <-r.Context().Done():
				return
			}
		}
		update := ConversationUpdate{Transcript: t}
		if err != nil {
			update.Error = err.Error()
		}
		_ = json.NewEncoder(w).Encode(update)
	})
	mux.HandleFunc("POST /conversation/follow", func(w http.ResponseWriter, r *http.Request) {
		var p ConversationFollow
		if !decodeRequest(w, r, &p) {
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		send := func(u ConversationUpdate) error {
			if err := json.NewEncoder(w).Encode(u); err != nil {
				return err
			}
			return http.NewResponseController(w).Flush()
		}
		// Fleet decides whether the key is local or remote; a remote one is
		// pushed by the gateway connection rather than read here.
		if err := fleetService.follow(r.Context(), p, firstCollect, send); err != nil && r.Context().Err() == nil {
			_ = send(ConversationUpdate{Error: err.Error()})
		}
	})
	serveFleet := func(pattern string, handler func(context.Context, *http.Request, http.ResponseWriter)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			handler(r.Context(), r, w)
		})
	}
	serveFleet("POST /fleet/desktop-state", func(ctx context.Context, _ *http.Request, w http.ResponseWriter) {
		entries, err := fleetService.db.DesktopState(ctx)
		writeFleet(w, entries, err)
	})
	serveFleet("POST /fleet/desktop-state/save", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var update store.DesktopUpdate
		if !decodeRequest(w, r, &update) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.saveDesktopState(ctx, update))
	})
	serveFleet("POST /fleet/assistant-read", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p assistantRead
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := d.assistantRead(ctx, p)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/assistant", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p gatewayapi.AssistantRequest
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Assistant(ctx, p)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/turn-completions", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p completionRequest
		if !decodeRequest(w, r, &p) {
			return
		}
		page, err := fleetService.turnCompletions(ctx, p)
		writeFleet(w, page, err)
	})
	serveFleet("POST /fleet/list", func(ctx context.Context, _ *http.Request, w http.ResponseWriter) {
		list, err := fleetService.List(ctx)
		writeFleet(w, list, err)
	})
	serveFleet("POST /fleet/follow", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Source string `json:"source"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		send := func(m FleetFeedMessage) error {
			if err := json.NewEncoder(w).Encode(m); err != nil {
				return err
			}
			return http.NewResponseController(w).Flush()
		}
		if err := fleetService.FollowList(ctx, p.Source, send); err != nil && r.Context().Err() == nil {
			_ = send(FleetFeedMessage{Source: p.Source, Error: err.Error()})
		}
	})
	serveFleet("POST /fleet/read", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			Tail   int    `json:"tail"`
			Before int64  `json:"before"`
			Cached bool   `json:"cached"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		if p.Before != 0 {
			t, err := fleetService.ReadEarlier(ctx, p.Key, p.Before, p.Tail)
			writeFleet(w, t, err)
			return
		}
		t, err := fleetService.ReadWindow(ctx, p.Key, p.Tail, p.Cached)
		writeFleet(w, t, err)
	})
	serveFleet("POST /fleet/last-events", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Keys []FleetEventKey `json:"keys"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.LastEvents(ctx, p.Keys)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/engines", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Machine string `json:"machine"`
			Startup bool   `json:"startup"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		if p.Startup && p.Machine == "" && fleetService.refresh != nil {
			if err := fleetService.refresh(ctx); err != nil {
				writeFleet(w, nil, err)
				return
			}
		}
		out, err := fleetService.EnginesFor(ctx, p.Machine)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/agents", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Machine string `json:"machine"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Agents(ctx, p.Machine)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/agents/sync-models", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Agent string `json:"agent"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		if fleetService.syncModels == nil {
			writeFleet(w, nil, errors.New("无法同步本机模型"))
			return
		}
		ok, err := fleetService.syncModels(ctx, p.Agent)
		writeFleet(w, ok, err)
	})
	serveFleet("POST /fleet/machines", func(ctx context.Context, _ *http.Request, w http.ResponseWriter) {
		out, err := fleetService.Machines(ctx)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/usage", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			From   time.Time `json:"from,omitempty"`
			To     time.Time `json:"to,omitempty"`
			Engine string    `json:"engine,omitempty"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Usage(ctx, store.UsageOptions{From: p.From, To: p.To, Engine: p.Engine})
		writeFleet(w, out, err)
	})
	newSession := func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p FleetNewSession
		if !decodeRequest(w, r, &p) {
			return
		}
		p.Interactive = p.Interactive || r.URL.Path == "/fleet/new/interactive"
		out, err := fleetService.NewSession(ctx, p)
		writeFleet(w, out, err)
	}
	serveFleet("POST /fleet/new", newSession)
	serveFleet("POST /fleet/new/interactive", newSession)
	serveFleet("POST /fleet/send-receipt", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p FleetSendReceipt
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.SendReceipt(ctx, p)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/send", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p FleetSend
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Send(ctx, p)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/prompt-suggestion", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			TurnID string `json:"turn_id"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		var suggestion string
		if route, ok := fleetService.controlRoute(ctx, p.Key); ok && route.kind == fleetManaged {
			suggestion = fleetService.manager.PromptSuggestion(ctx, route.managed, p.TurnID)
		}
		writeFleet(w, suggestion, nil)
	})
	serveFleet("POST /fleet/schedules", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p store.ScheduleRequest
		if !decodeRequest(w, r, &p) {
			return
		}
		client, ok := fleetService.remoteClient().(interface {
			Schedules(context.Context, store.ScheduleRequest) (store.ScheduleReply, error)
		})
		if !ok {
			writeFleet(w, nil, fleetService.remoteUnavailable("访问定时任务"))
			return
		}
		out, err := client.Schedules(ctx, p)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/queue-snapshot", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key string `json:"key"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.QueueSnapshot(ctx, p.Key)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/queue", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key string `json:"key"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Queued(ctx, p.Key)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/steer", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			TurnID string `json:"turn_id"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Steer(ctx, p.Key, p.TurnID)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/remove", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			TurnID string `json:"turn_id"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.RemoveQueued(ctx, p.Key, p.TurnID))
	})
	serveFleet("POST /fleet/approval", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p daemonapi.FleetApproval
		if !decodeRequest(w, r, &p) {
			return
		}
		mode, err := fleetService.SetApproval(ctx, p)
		writeFleet(w, mode, err)
	})
	serveFleet("POST /fleet/action", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p FleetActionReply
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.ReplyAction(ctx, p))
	})
	serveFleet("POST /fleet/cancel", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			TurnID string `json:"turn_id"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.CancelTurn(ctx, p.Key, p.TurnID))
	})
	serveFleet("POST /fleet/btw", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p daemonapi.BTWRequest
		if !decodeRequest(w, r, &p) {
			return
		}
		answer, err := fleetService.answerAside(ctx, p.Key, p.Question)
		writeFleet(w, answer, err)
	})
	serveFleet("POST /fleet/btw/turn", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p daemonapi.BTWTurnRequest
		if !decodeRequest(w, r, &p) {
			return
		}
		if !p.Stream {
			result, err := fleetService.asideTurn(ctx, p, nil)
			writeFleet(w, result, err)
			return
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		w.Header().Set("Content-Type", "application/x-ndjson")
		enc := json.NewEncoder(w)
		result, err := fleetService.asideTurn(ctx, p, func(e engine.Event) {
			if enc.Encode(daemonapi.BTWTurnResult{Event: &e}) != nil || http.NewResponseController(w).Flush() != nil {
				cancel()
			}
		})
		if err != nil {
			result.Error = err.Error()
		}
		_ = enc.Encode(result)
	})
	serveFleet("POST /fleet/fork-target", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p daemonapi.ForkRequest
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.ForkTarget(ctx, p.Key, p.Target, p.Prompt)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/fork", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			At     string `json:"at,omitempty"`
			Prompt string `json:"prompt"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Fork(ctx, p.Key, p.At, p.Prompt)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/compact", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			Prompt string `json:"prompt"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Compact(ctx, p.Key, p.Prompt)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/quota", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Engine  string `json:"engine"`
			Machine string `json:"machine"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Quota(ctx, p.Engine, p.Machine)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/archive", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key      string `json:"key"`
			Archived bool   `json:"archived"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.Archive(ctx, p.Key, p.Archived))
	})
	serveFleet("POST /fleet/rename", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key  string `json:"key"`
			Name string `json:"name"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.Rename(ctx, p.Key, p.Name))
	})
	serveFleet("POST /fleet/mark-read", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Marks map[string]time.Time `json:"marks"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.MarkRead(ctx, p.Marks))
	})
	serveFleet("POST /fleet/attach", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key string `json:"key"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.AttachInfo(ctx, p.Key)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/workspaces", func(ctx context.Context, _ *http.Request, w http.ResponseWriter) {
		out, err := fleetService.Workspaces(ctx)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/workspace/create", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Name string `json:"name"`
			Path string `json:"path"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.CreateWorkspace(ctx, p.Name, p.Path))
	})
	serveFleet("POST /fleet/workspace/rename", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Old string `json:"old"`
			New string `json:"new"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.RenameWorkspace(ctx, p.Old, p.New))
	})
	serveFleet("POST /fleet/workspace/create-on", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var req FleetWorkspaceDirectories
		if !decodeRequest(w, r, &req) {
			return
		}
		req.Create = true
		writeFleet(w, struct{}{}, fleetService.SaveWorkspaceDirectoriesOn(ctx, req))
	})
	serveFleet("POST /fleet/workspace/directories", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p FleetWorkspaceDirectories
		if !decodeRequest(w, r, &p) {
			return
		}
		if p.Machine != "" {
			writeFleet(w, struct{}{}, fleetService.SaveWorkspaceDirectoriesOn(ctx, p))
			return
		}
		writeFleet(w, struct{}{}, fleetService.SaveWorkspaceDirectories(ctx, p))
	})
	serveFleet("POST /fleet/workspace/remove", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Name string `json:"name"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.RemoveWorkspace(ctx, p.Name))
	})
	serveFleet("POST /fleet/workspace/pin", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Name   string `json:"name"`
			Pinned bool   `json:"pinned"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.SetWorkspacePinned(ctx, p.Name, p.Pinned))
	})
	serveFleet("POST /fleet/workspace/move", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Name  string `json:"name"`
			Delta int    `json:"delta"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.MoveWorkspace(ctx, p.Name, p.Delta))
	})
	serveFleet("POST /fleet/workspace/from-project", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Engine       string `json:"engine"`
			ProjectID    string `json:"project_id"`
			Name         string `json:"name"`
			FallbackPath string `json:"fallback_path"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.ConvertProjectToWorkspace(ctx, p.Engine, p.ProjectID, p.Name, p.FallbackPath)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/session/workspace-override", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key         string `json:"key"`
			WorkspaceID string `json:"workspace_id"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.SetSessionWorkspaceOverride(ctx, p.Key, p.WorkspaceID))
	})
	serveFleet("POST /fleet/review", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p ReviewAction
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Review(ctx, p)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/workspace-rules", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var action WorkspaceRulesAction
		if !decodeRequest(w, r, &action) {
			return
		}
		out, err := fleetService.WorkspaceRules(ctx, action)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/workspace-groups", func(ctx context.Context, _ *http.Request, w http.ResponseWriter) {
		out, err := fleetService.WorkspaceGroups(ctx)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/workspace-groups/mapping", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var req store.WorkspaceMapping
		if !decodeRequest(w, r, &req) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.SetWorkspaceMapping(ctx, req))
	})
	serveFleet("POST /fleet/workspace-groups/merge", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			IDs  []string `json:"ids"`
			Name string   `json:"name"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.MergeWorkspaces(ctx, p.IDs, p.Name)
		writeFleet(w, out, err)
	})
	// The settings page reads and writes the daemon's gateway client here. The
	// token never leaves the daemon; a save that leaves it empty keeps the
	// stored one.
	serveFleet("POST /settings/remote", func(_ context.Context, _ *http.Request, w http.ResponseWriter) {
		writeFleet(w, fleetService.RemoteSettings(), nil)
	})
	serveFleet("POST /settings/remote/save", func(_ context.Context, r *http.Request, w http.ResponseWriter) {
		var p RemoteSettingsChange
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.SetRemote(p)
		writeFleet(w, out, err)
	})
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(d.log, "conversation socket:", err)
		}
	}()
	return func() {
		_ = server.Close()
		<-done
	}, nil
}

func decodeRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(target); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func writeFleet(w http.ResponseWriter, value any, err error) {
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, store.ErrSendUnknown) {
			status = http.StatusGatewayTimeout
		} else if errors.Is(err, store.ErrHistoryCursor) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
