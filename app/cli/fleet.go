//go:build darwin || linux

package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/spf13/cobra"
)

// Unlike the older --remote database commands, fleet needs only [remote].
func fleetCommand(opts *options) *cobra.Command {
	root := &cobra.Command{Use: "fleet", Short: "discover machines and manage conversations through the configured Gateway"}
	root.Example = "  oneagent fleet sessions --scope main --status unfinished --brief\n  oneagent fleet search --role user --project dynamo -- 原地升级\n  oneagent fleet read MACHINE:ENGINE:ID --day yesterday --brief --json\n  oneagent fleet completions --after 0 --json"
	addGroupHelp(root)
	var client *gatewayclient.Client
	var localMachine string
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load(opts.config)
		if err != nil {
			return err
		}
		if !cfg.RemoteEnabled() {
			return errors.New("configure and enable [remote].url and token")
		}
		// A long-lived assistant must not read another account while its
		// supervisor is restarting after a local configuration change.
		if expected := os.Getenv("ONEAGENT_FLEET_SCOPE"); expected != "" {
			actual := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimRight(cfg.Remote.URL, "/")+"\x00"+cfg.Remote.Token)))
			if actual != expected {
				return errors.New("assistant gateway changed; wait for restart")
			}
		}
		localMachine = cfg.Machine
		client, err = gatewayclient.Open(gatewayclient.GatewayOptions(cfg.Remote.GatewayRoute))
		return err
	}
	machines := &cobra.Command{Use: "machines", Short: "list machine heartbeats, including offline machines", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		rows, err := client.Machines(cmd.Context())
		if err != nil {
			return err
		}
		if !opts.json {
			return printFleetMachines(cmd.OutOrStdout(), rows)
		}
		return output(rows, opts, cmd.OutOrStdout())
	}}
	var q store.SessionQuery
	var day, basis, query, status, scope string
	var brief bool
	var offset, limit int
	list := &cobra.Command{Use: "sessions", Short: "list sessions, optionally include message evidence with --brief", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if err := checkFleetScope(scope); err != nil {
			return err
		}
		if brief && !cmd.Flags().Changed("limit") {
			limit = 5
		}
		if brief && limit > 12 {
			return errors.New("--brief allows at most 12 sessions per page")
		}
		day = fleetDay(day)
		if day != "" {
			if _, err := time.Parse(time.DateOnly, day); err != nil {
				return err
			}
		}
		if (basis != "started" && basis != "updated" && basis != "overlap") || limit <= 0 || offset < 0 {
			return errors.New("expect started, updated or overlap, positive limit and non-negative offset")
		}
		if basis == "overlap" && day == "" {
			return errors.New("--basis overlap requires --day; verify candidates with fleet read --day")
		}
		// The REST limit applies before date/title filters. Ask for all matching
		// metadata and page locally so older days are not silently truncated.
		rows, listed, err := client.List(cmd.Context(), q)
		if err != nil {
			return err
		}
		var refs []store.Ref
		items := []map[string]any{}
		now := time.Now()
		total, missing := 0, 0
		counts := make(map[string]int)
		switch status {
		case "", "cancelled", "unfinished", "input_required", store.StatusInProgress, store.StatusIncomplete, store.StatusFailed, store.StatusCompleted, store.StatusHeld:
		default:
			return errors.New("invalid session status")
		}
		for _, r := range rows {
			if !fleetScopeMatch(r, scope) || !fleetSessionMatch(r, query) {
				continue
			}
			reported := r.Status
			r = fleet.ObservedSession(r, now)
			ts := &r.Updated
			if basis == "started" {
				ts = r.Started
			}
			if basis == "overlap" {
				// Index timestamps can rule out a candidate but never prove
				// activity. Keep unknown or inconsistent intervals for inspection.
				if r.Started == nil || r.Started.IsZero() || r.Updated.IsZero() || r.Updated.Before(*r.Started) {
					missing++
				} else if r.Started.Local().Format(time.DateOnly) > day || r.Updated.Local().Format(time.DateOnly) < day {
					continue
				}
			} else if day != "" {
				if ts == nil || ts.IsZero() {
					missing++
					continue
				}
				if ts.Local().Format(time.DateOnly) != day {
					continue
				}
			}
			if status != "" {
				match := r.Status == status
				if status == "unfinished" {
					match = r.Status == store.StatusInProgress || r.Status == store.StatusFailed ||
						r.Status == store.StatusHeld || r.Status == store.StatusIncomplete
				}
				if status == "input_required" {
					match = r.Status == store.StatusIncomplete && r.IncompleteReason == store.ReasonInputRequired
				}
				if !match {
					continue
				}
			}
			counts[r.Status]++
			total++
			if total <= offset || len(items) >= limit {
				continue
			}
			item := map[string]any{
				"ref": r.Ref.String(), "title": r.Title, "status": r.Status, "reason": r.IncompleteReason,
				"machine": r.Machine, "engine": r.Engine, "cwd": r.CWD, "started_at": localStamp(r.Started),
				"updated_at": localStamp(&r.Updated), "archived": r.Archived, "subagent": fleet.IsChild(r),
			}
			if r.State != "" {
				item["state"] = r.State
			}
			if reported != r.Status {
				item["reported_status"] = reported
			}
			if r.Workspace != "" {
				item["workspace"] = r.Workspace
			}
			items = append(items, item)
			refs = append(refs, r.Ref)
		}
		var next any
		if total-offset > len(items) {
			next = offset + len(items)
		}
		gaps := 0
		if brief {
			ctx, cancel := context.WithTimeout(cmd.Context(), 12*time.Second)
			defer cancel()
			view := fleetReadOptions{day: day, brief: true, chars: 360}
			fleet.InspectChats(ctx, client, refs, func(i int, tr store.Transcript, err error) {
				if err != nil {
					items[i]["evidence_error"] = "unavailable"
					return
				}
				evidence := view.result(refs[i], tr)
				// The list includes the native state. Older transcript endpoints
				// may return only the previous managed status.
				delete(evidence, "status")
				items[i]["evidence"] = evidence
			})
			for _, item := range items {
				if item["evidence_error"] != nil {
					gaps++
				}
			}
		}
		incomplete := listed > len(rows)
		if !opts.json {
			return printFleetSessions(cmd.OutOrStdout(), items, total, next, day, basis, scope, incomplete)
		}
		return output(map[string]any{"scope": scope, "partial": incomplete || gaps > 0, "gaps": gaps, "sessions": items, "counts": counts, "status": status, "total": total, "day": day, "basis": basis, "candidate_only": basis == "overlap", "timezone": time.Local.String(), "offset": offset, "missing": missing, "next": next}, opts, cmd.OutOrStdout())
	}}
	f := list.Flags()
	f.BoolVar(&brief, "brief", false, "include first and latest request and last reply per session (default 5 sessions, max 12)")
	f.StringVar(&scope, "scope", "all", "main, subagents or all, before counting and paging")
	f.StringVar(&q.Workspace, "workspace", "", "named workspace")
	f.StringVar(&q.Machine, "machine", "", "only this machine")
	f.StringVar(&q.Engine, "engine", "", "only this engine")
	f.StringVar(&q.CWD, "cwd", "", "directory and its subdirectories")
	f.BoolVar(&q.Archived, "archived", false, "only archived sessions")
	f.StringVar(&day, "day", "", "local YYYY-MM-DD, today or yesterday")
	f.StringVar(&basis, "basis", "updated", "started, updated, or overlap (possible activity only; check messages with read --day)")
	f.StringVar(&status, "status", "", "in_progress, incomplete, failed, held, cancelled, completed, input_required or unfinished")
	f.StringVar(&query, "query", "", "title substring, exact ref or UUID prefix (at least 8 characters)")
	f.IntVar(&offset, "offset", 0, "continue from next")
	f.IntVar(&limit, "limit", 30, "maximum output rows (default 5 with --brief)")
	var view fleetReadOptions
	read := &cobra.Command{Use: "read REF", Short: "read by full ref or unique UUID prefix (8+), page by text, day and turn", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ref, err := resolveFleetRead(cmd.Context(), client, args[0])
		if err != nil {
			return err
		}
		view.day = fleetDay(view.day)
		if view.brief {
			if view.tail || cmd.Flags().Changed("offset") || cmd.Flags().Changed("limit") {
				return errors.New("--brief cannot be combined with --tail, --offset or --limit")
			}
			if view.chars == 0 {
				view.chars = 600
			}
		} else if !opts.json && !cmd.Flags().Changed("chars") {
			view.chars = 1200
		}
		view.page = cmd.Flags().Changed("offset") || view.query != "" || view.turn != ""
		if err := view.validate(); err != nil {
			return err
		}
		tr, err := client.Read(cmd.Context(), fleet.ReadParams{Ref: ref, View: session.ViewChat})
		if err != nil {
			return err
		}
		if tr.Session != "" && tr.Session != ref.String() {
			return errors.New("transcript session mismatch")
		}
		result := view.result(ref, tr)
		if !opts.json {
			return printFleetRead(cmd.OutOrStdout(), result)
		}
		return output(result, opts, cmd.OutOrStdout())
	}}
	read.Flags().BoolVar(&view.brief, "brief", false, "first and latest request and latest reply, preserving both ends (default 600 characters)")
	read.Flags().IntVar(&view.limit, "limit", 8, "maximum messages (100 max)")
	read.Flags().IntVar(&view.chars, "chars", 0, "limit each message to 80-6000 characters (text default 1200, JSON full, 0 for full)")
	read.Flags().IntVar(&view.offset, "offset", 0, "skip matched messages from the start (from the end with --tail)")
	read.Flags().BoolVar(&view.tail, "tail", false, "last matching messages in transcript order; use --tail --offset NEXT for older matches")
	read.Flags().StringVar(&view.query, "query", "", "case-insensitive literal substring of user or assistant messages")
	read.Flags().StringVar(&view.day, "day", "", "filter by local message timestamp (YYYY-MM-DD, today or yesterday), not session update time")
	read.Flags().StringVar(&view.role, "role", "", "only user requests or assistant replies (user, assistant)")
	read.Flags().StringVar(&view.turn, "turn", "", "exact turn ID")
	root.AddCommand(machines, list, read, fleetSearch(opts, func() (*gatewayclient.Client, string) { return client, localMachine }))
	var after int64
	var pageSize int
	completions := &cobra.Command{Use: "completions", Short: "read completed and failed turns; after=0 returns only the current cursor", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if after < 0 || pageSize < 1 || pageSize > 500 {
			return errors.New("expect non-negative --after and --limit between 1 and 500")
		}
		page, err := client.TurnCompletions(cmd.Context(), after, pageSize)
		if err != nil {
			return err
		}
		if !opts.json {
			return printFleetCompletions(cmd.OutOrStdout(), page, after)
		}
		return output(page, opts, cmd.OutOrStdout())
	}}
	completions.Flags().Int64Var(&after, "after", 0, "exclusive cursor from the previous page's next")
	completions.Flags().IntVar(&pageSize, "limit", 100, "maximum number of turns (1-500)")
	var requestID, runMachine, runEngine string
	receipt := &cobra.Command{Use: "receipt [REF]", Short: "check acceptance of a send (REF) or run (--machine and --engine) without retrying", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if !turnresult.ValidID(requestID) {
			return errors.New("provide a valid --request-id from the original submission")
		}
		var result store.SendReceipt
		var err error
		switch {
		case len(args) == 1 && runMachine == "" && runEngine == "":
			ref, parseErr := store.ParseRef(args[0])
			if parseErr != nil {
				return parseErr
			}
			result, err = client.SendReceipt(cmd.Context(), ref, requestID)
		case len(args) == 0 && runMachine != "" && runEngine != "":
			result, err = client.RunReceipt(cmd.Context(), runMachine, runEngine, requestID)
		default:
			return errors.New("provide either REF for send or both --machine and --engine for run")
		}
		if err != nil {
			return err
		}
		return output(map[string]any{"request_id": requestID, "receipt": result}, opts, cmd.OutOrStdout())
	}}
	receipt.Flags().StringVar(&requestID, "request-id", "", "ID used for the original submission")
	receipt.Flags().StringVar(&runMachine, "machine", "", "original machine for run")
	receipt.Flags().StringVar(&runEngine, "engine", "", "original engine for run")
	root.AddCommand(completions, receipt)
	for _, kind := range []string{"run", "send"} {
		var machine, engineName, cwd, id string
		var execute bool
		action := &cobra.Command{Use: kind + " TEXT", Short: "preview a Gateway command, or submit with --execute and --request-id", Args: cobra.ExactArgs(1)}
		if kind == "send" {
			action.Use = "send REF TEXT"
			action.Args = cobra.ExactArgs(2)
		} else {
			action.Flags().StringVar(&machine, "machine", "", "destination machine")
			action.Flags().StringVar(&engineName, "engine", "", "agent engine")
			action.Flags().StringVar(&cwd, "cwd", "", "absolute working directory")
		}
		action.Flags().StringVar(&id, "request-id", "", "request ID from the preview")
		action.Flags().BoolVar(&execute, "execute", false, "submit this exact command")
		action.RunE = func(cmd *cobra.Command, args []string) error {
			if !execute && id == "" {
				var key [16]byte
				if _, err := rand.Read(key[:]); err != nil {
					return err
				}
				id = hex.EncodeToString(key[:])
			}
			if !turnresult.ValidID(id) || strings.TrimSpace(args[len(args)-1]) == "" {
				return errors.New("provide text and a valid --request-id from the preview")
			}
			command := store.Command{Kind: kind, RequestKey: id}
			if kind == "send" {
				ref, err := store.ParseRef(args[0])
				if err != nil {
					return err
				}
				machine, command.Engine, command.NativeID = ref.Machine, ref.Engine, ref.NativeID
				command.Text, command.Queue = args[1], true
			} else {
				if machine == "" || engineName == "" || !filepath.IsAbs(cwd) {
					return errors.New("provide --machine --engine and absolute --cwd")
				}
				command.Engine, command.CWD, command.Prompt = engineName, cwd, args[0]
			}
			if !execute {
				return output(map[string]any{"preview": command, "machine": machine, "request_id": id}, opts, cmd.OutOrStdout())
			}
			receipt, err := gatewayclient.DispatchSession(cmd.Context(), client, machine, command)
			if err != nil {
				return fmt.Errorf("check request_id %s before retrying: %w", id, err)
			}
			return output(map[string]any{"request_id": id, "receipt": receipt}, opts, cmd.OutOrStdout())
		}
		root.AddCommand(action)
	}
	return root
}

func localStamp(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.Local().Format(time.RFC3339Nano)
}
