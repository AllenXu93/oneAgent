// Package gatewayclient reads and controls sessions through a oneagent
// gateway, the same HTTP API the phone uses. A client needs a control token;
// it never reaches the shared database.
package gatewayclient

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/AllenXu93/oneAgent/pkg/gatewayhttp"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

// Options configures a Client. URL is the gateway's base address; Token is a
// control token. CA is an optional PEM file to trust in addition to the system
// roots, for a gateway with a self-signed certificate.
type Options gatewayhttp.Options

// GatewayOptions keeps the transport policy with its credentials.
func GatewayOptions(route config.GatewayRoute) Options {
	return Options{
		URL: route.URL, Token: route.Token, CA: route.CA,
		RequireTLS: route.RequireTLS, DisableCompression: route.DisableCompression,
	}
}

// Client is an HTTP client for the gateway's /v1 API.
type Client struct {
	client *gatewayhttp.Client
	// stream is the same transport with HTTP/2 off and no overall timeout: a
	// WebSocket lives past any request deadline, and an upgrade needs HTTP/1.1.
	stream *http.Client
}

// Open validates the options and returns a Client. It makes no network request;
// a broken gateway surfaces on the first List, Read or Dispatch.
func Open(opts Options) (*Client, error) {
	client, err := gatewayhttp.New(gatewayhttp.Options(opts), time.Minute)
	if err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	stream := *client.Client
	stream.Timeout = 0
	if transport, ok := client.Transport.(*http.Transport); ok {
		one := transport.Clone()
		one.ForceAttemptHTTP2 = false
		one.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		one.ResponseHeaderTimeout = 0
		stream.Transport = one
	}
	return &Client{client: client, stream: &stream}, nil
}

// List returns the sessions the machines' daemons collected, newest first, and
// how many matched before Limit. A zero Limit asks for all of them.
func (c *Client) List(ctx context.Context, q store.SessionQuery) ([]store.Session, int, error) {
	values := url.Values{}
	set := func(name, value string) {
		if value != "" {
			values.Set(name, value)
		}
	}
	set("machine", q.Machine)
	set("engine", q.Engine)
	set("cwd", q.CWD)
	set("workspace", q.Workspace)
	set("workspace_id", q.WorkspaceID)
	if q.Active {
		values.Set("active", "true")
	}
	if q.Managed {
		values.Set("managed", "true")
	}
	if q.Archived {
		values.Set("archived", "true")
	}
	// The gateway defaults to 100 rows; zero means every row, as the shared
	// database query does.
	values.Set("limit", strconv.Itoa(q.Limit))
	var out struct {
		Sessions []store.Session `json:"sessions"`
		Total    int             `json:"total"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/sessions?"+values.Encode(), nil, &out); err != nil {
		return nil, 0, err
	}
	return out.Sessions, out.Total, nil
}

// MarkReads shares read marks with the gateway, keyed by store.Ref.String(), so
// this account's other devices stop showing those sessions unread. An older
// mark does not replace a newer one.
func (c *Client) MarkReads(ctx context.Context, marks map[string]time.Time) error {
	if len(marks) == 0 {
		return nil
	}
	return c.do(ctx, http.MethodPost, "/v1/sessions/read", map[string]any{"marks": marks}, nil)
}

// Machines lists every machine the gateway's database has heard from, most
// recently seen first.
func (c *Client) Machines(ctx context.Context) ([]store.MachineStatus, error) {
	var out []store.MachineStatus
	if err := c.do(ctx, http.MethodGet, "/v1/machines", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Usage returns the token totals the gateway aggregates between From and To.
func (c *Client) Usage(ctx context.Context, opts store.UsageOptions) ([]store.UsageRow, error) {
	values := url.Values{}
	if !opts.From.IsZero() {
		values.Set("from", opts.From.UTC().Format(time.RFC3339))
	}
	if !opts.To.IsZero() {
		values.Set("to", opts.To.UTC().Format(time.RFC3339))
	}
	if opts.Engine != "" {
		values.Set("engine", opts.Engine)
	}
	path := "/v1/usage"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out []store.UsageRow
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Workspaces lists the server's workspaces with the machine workspaces merged
// into each. The IDs are the server's own; a machine workspace keeps the ID its
// registry gave it.
func (c *Client) Workspaces(ctx context.Context) ([]store.WorkspaceGroup, error) {
	var out []store.WorkspaceGroup
	if err := c.do(ctx, http.MethodGet, "/v1/workspaces", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) SetWorkspaceMapping(ctx context.Context, req store.WorkspaceMapping) error {
	return c.do(ctx, http.MethodPut, "/v1/workspaces/mapping", req, nil)
}

// MergeWorkspaces moves the members of ids[1:] into ids[0]. The server refuses
// workspaces that do not share a git address.
func (c *Client) MergeWorkspaces(ctx context.Context, ids []string, name string) (store.WorkspaceGroup, error) {
	var out store.WorkspaceGroup
	body := struct {
		IDs  []string `json:"ids"`
		Name string   `json:"name,omitempty"`
	}{ids, name}
	if err := c.do(ctx, http.MethodPost, "/v1/workspaces/merge", body, &out); err != nil {
		return out, err
	}
	return out, nil
}

// Read returns a page of a collected session's transcript, or all of its stored
// events when Tail and After are both zero.
func (c *Client) Read(ctx context.Context, p fleet.ReadParams) (store.Transcript, error) {
	values := url.Values{}
	switch {
	case p.Raw:
		values.Set("view", "raw")
	case p.View != "":
		values.Set("view", string(p.View))
	}
	if p.After > 0 {
		values.Set("after", strconv.FormatInt(p.After, 10))
	}
	if p.Before > 0 {
		values.Set("before", strconv.FormatInt(p.Before, 10))
	}
	if p.Window {
		values.Set("window", "true")
	}
	if p.Tail > 0 {
		values.Set("tail", strconv.Itoa(p.Tail))
	}
	if p.SkipCanonical {
		values.Set("skip_canonical", "true")
	}
	if p.Tail == 0 && p.After == 0 {
		// The gateway otherwise answers with the last 200 entries. A caller
		// without a cursor or a tail wants the complete history.
		values.Set("all", "true")
	}
	path := "/v1/sessions/" + url.PathEscape(p.Ref.String()) + "/events"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out store.Transcript
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return store.Transcript{}, err
	}
	return out, nil
}

// Machine returns what a machine's daemon last reported: its CLIs, models and
// skills. It is how a client offers the right agents for a remote machine
// instead of assuming the local ones.
func (c *Client) Machine(ctx context.Context, machine string) (store.MachineInfo, error) {
	if machine == "" {
		return store.MachineInfo{}, errors.New("gateway: machine is required")
	}
	var out store.MachineInfo
	if err := c.do(ctx, http.MethodGet, "/v1/machines/"+url.PathEscape(machine), nil, &out); err != nil {
		return store.MachineInfo{}, err
	}
	return out, nil
}

// DispatchSession decodes the session identity once at the transport boundary.
func DispatchSession(ctx context.Context, client interface {
	Dispatch(context.Context, string, store.Command) (string, error)
}, machine string, command store.Command) (gatewayapi.SessionReceipt, error) {
	var receipt gatewayapi.SessionReceipt
	out, err := client.Dispatch(ctx, machine, command)
	if err != nil {
		return receipt, err
	}
	if err = json.Unmarshal([]byte(out), &receipt); err != nil {
		// Legacy sends may acknowledge acceptance without a structured receipt.
		// A caller using a request ID verifies the turn identity separately.
		if command.Kind == "send" || (command.Kind == "run" && command.Resume != "") {
			return gatewayapi.SessionReceipt{}, nil
		}
		return receipt, fmt.Errorf("读取远端回执: %w", err)
	}
	if command.Kind == "fork" && receipt.ID == "" {
		return receipt, errors.New("分支回执缺少新会话标识")
	}
	return receipt, nil
}

// Dispatch sends a command to a machine through the gateway and returns the
// daemon's result as JSON, the same output fleet.Dispatch returns.
func (c *Client) Dispatch(ctx context.Context, machine string, command store.Command) (string, error) {
	switch command.Kind {
	case "run", "fork":
		body := gatewayapi.RunRequest{
			Machine: machine, Engine: command.Engine, CWD: command.CWD,
			Workspace: command.Workspace, CreateWorkspace: command.CreateWorkspace,
			Worktree: command.Worktree, Resume: command.Resume, Fork: command.Fork,
			ForkAt: command.ForkAt, Force: command.Force, Name: command.Name,
			Prompt: command.Prompt, Model: command.Model, Effort: command.Effort, ServiceTier: command.ServiceTier,
			Images: command.Images, AttachmentIDs: command.AttachmentIDs, RequestID: command.RequestKey,
		}
		if command.Kind == "fork" {
			if command.ForkTarget == nil || !command.ForkTarget.Valid() {
				return "", errors.New("invalid fork target")
			}
			return c.command(ctx, http.MethodPost, "/v1/sessions/fork", gatewayapi.ForkRequest{RunRequest: body, Target: *command.ForkTarget})
		}
		// Older gateways may drop fork fields while translating the HTTP
		// request. An explicit route makes those gateways reject a copy.
		path := "/v1/sessions"
		if command.Interactive {
			// A legacy gateway must reject this request, never run it unattended.
			path += "/interactive"
		} else if command.IsAgyCopy() {
			path += "/copy-history"
		}
		return c.command(ctx, http.MethodPost, path, body)

	case "send":
		ref, err := refOf(machine, command)
		if err != nil {
			return "", err
		}
		body := gatewayapi.SendRequest{
			Text: command.Text, Images: command.Images, Model: command.Model,
			Effort: command.Effort, ServiceTier: command.ServiceTier, Queue: command.Queue, TurnID: command.TurnID,
			ManagedID: command.ID, AttachmentIDs: command.AttachmentIDs, RequestID: command.RequestKey,
		}
		return c.command(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(ref.String())+"/messages", body)

	case "set_approval":
		ref, err := refOf(machine, command)
		if err != nil {
			return "", err
		}
		if command.ApprovalChange == nil || !command.ApprovalChange.RemoteAllowed() {
			return "", errors.New("gateway: unsupported approval mode")
		}
		return c.command(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(ref.String())+"/approval", command.ApprovalChange)
	case "reply_action":
		ref, err := refOf(machine, command)
		if err != nil {
			return "", err
		}
		if command.ActionReply == nil {
			return "", errors.New("gateway: an action reply is required")
		}
		path := "/v1/sessions/" + url.PathEscape(ref.String()) + "/turns/" + url.PathEscape(command.TurnID) + "/actions/" + url.PathEscape(command.ActionID)
		return "", c.do(ctx, http.MethodPost, path, command.ActionReply, nil)

	case "queue":
		ref, err := refOf(machine, command)
		if err != nil {
			return "", err
		}
		path := "/v1/sessions/" + url.PathEscape(ref.String()) + "/queue"
		if command.WithControls {
			path += "?controls=1"
		}
		return c.command(ctx, http.MethodGet, path, nil)

	case "steer", "remove", "cancel", "stop":
		ref, err := refOf(machine, command)
		if err != nil {
			return "", err
		}
		body := map[string]any{"turn_id": command.TurnID, "managed_id": command.ID}
		return c.command(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(ref.String())+"/"+command.Kind, body)

	case "rename":
		ref, err := refOf(machine, command)
		if err != nil {
			return "", err
		}
		return c.command(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(ref.String())+"/rename", map[string]string{"title": command.Name})

	case "archive":
		ref, err := refOf(machine, command)
		if err != nil {
			return "", err
		}
		body := map[string]any{"archived": command.Archived, "managed_id": command.ID}
		return c.command(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(ref.String())+"/archive", body)

	case "workspace_dirs", "workspace_create":
		path := "/v1/workspaces/directories"
		body := map[string]any{"machine": machine, "name": command.Name, "paths": command.Paths}
		if command.Kind == "workspace_create" {
			path = "/v1/workspaces/create"
			body["create_missing"] = command.CreateMissing
		}
		return c.command(ctx, http.MethodPost, path, body)
	}
	return "", fmt.Errorf("gateway: command %q is not supported", command.Kind)
}

// refOf names the session a command acts on. The shared database identifies a
// managed session by ID; the gateway's routes identify it by its collected ref,
// so a cross-machine caller carries both.
func refOf(machine string, command store.Command) (store.Ref, error) {
	if command.Engine == "" || command.NativeID == "" {
		return store.Ref{}, fmt.Errorf("gateway: %s needs the session's engine and native id", command.Kind)
	}
	return store.Ref{Machine: machine, Engine: command.Engine, NativeID: command.NativeID}, nil
}

// command posts a command and unwraps the daemon's JSON result from the
// gateway's envelope.
func (c *Client) command(ctx context.Context, method, path string, body any) (string, error) {
	var out gatewayapi.CommandReply[json.RawMessage]
	if err := c.do(ctx, method, path, body, &out); err != nil {
		return "", err
	}
	if len(out.Result) == 0 {
		return "", nil
	}
	var text string
	if json.Unmarshal(out.Result, &text) == nil {
		return text, nil
	}
	return string(out.Result), nil
}

func (c *Client) do(ctx context.Context, method, path string, body any, target any) error {
	resp, err := c.client.DoJSON(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	limit := int64(8 << 20)
	if _, machineInfo := target.(*store.MachineInfo); machineInfo {
		// Match the machine ingest bound, including escaped skill bodies.
		limit = 64 << 20
	}
	switch target.(type) {
	case *turnresult.Reply, *turnresult.Content:
		limit = turnresult.MaxImageJSON
	}
	data, err := gatewayhttp.ReadBody(resp.Body, resp.Header.Get("Content-Encoding"), limit)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if _, ok := target.(*store.TurnCompletionPage); ok && (resp.StatusCode == 404 || resp.StatusCode == 405 || resp.StatusCode == 501) {
			return store.ErrNotificationsUnavailable
		}
		var failure struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &failure) == nil && failure.Error != "" {
			return &responseError{status: resp.StatusCode, message: failure.Error}
		}
		return &responseError{status: resp.StatusCode, message: fmt.Sprintf("gateway: %s %s: %s", method, path, http.StatusText(resp.StatusCode))}
	}
	if target == nil {
		return nil
	}
	if err = json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("gateway: decode response: %w", err)
	}
	return nil
}

type responseError struct {
	status  int
	message string
}

func (e *responseError) Error() string { return e.message }

// IsStatus distinguishes a gateway rejection from a transport failure.
func IsStatus(err error, codes ...int) bool {
	var response *responseError
	if !errors.As(err, &response) {
		return false
	}
	for _, code := range codes {
		if code == response.status {
			return true
		}
	}
	return false
}

func (c *Client) TurnCompletions(ctx context.Context, after int64, limit int) (store.TurnCompletionPage, error) {
	var page store.TurnCompletionPage
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/v1/notifications/completions?after=%d&limit=%d", after, limit), nil, &page)
	return page, err
}

// RunReceipt resolves a previous run without creating another session.
func (c *Client) RunReceipt(ctx context.Context, machine, engine, requestID string) (store.SendReceipt, error) {
	var out store.SendReceipt
	q := url.Values{"machine": {machine}, "engine": {engine}}
	err := c.do(ctx, http.MethodGet, "/v1/run-receipts/"+url.PathEscape(requestID)+"?"+q.Encode(), nil, &out)
	return out, err
}

// SendReceipt returns the current state of an identified send.
func (c *Client) SendReceipt(ctx context.Context, ref store.Ref, requestID string) (store.SendReceipt, error) {
	var out store.SendReceipt
	err := c.do(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(ref.String())+"/messages/"+url.PathEscape(requestID), nil, &out)
	return out, err
}

// SendOutcomeUnknown reports a transport failure or a gateway that timed out
// after putting the command in the owner's queue.
func SendOutcomeUnknown(err error) bool {
	var network *url.Error
	return IsStatus(err, http.StatusGatewayTimeout) || errors.As(err, &network) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded)
}

func (c *Client) SetSessionFlags(ctx context.Context, changes map[string]store.SessionFlags) error {
	return c.do(ctx, http.MethodPost, "/v1/sessions/flags", changes, nil)
}
