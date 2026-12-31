//go:build darwin || linux

package cli

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/spf13/cobra"
)

// Never use local search snippets as proof. Only the configured Gateway can
// supply titles, references and excerpts, even when local history is richer.
func fleetSearch(opts *options, get func() (*gatewayclient.Client, string)) *cobra.Command {
	var project, related, scope, day, role string
	var start, limit int
	cmd := &cobra.Command{Use: "search QUERY", Short: "find locally indexed chat messages and verify excerpts through Gateway", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 42*time.Second)
		defer cancel()
		if err := checkFleetScope(scope); err != nil {
			return err
		}
		v := fleetReadOptions{query: strings.TrimSpace(args[0]), limit: 3, chars: 220, day: fleetDay(day), role: role}
		if v.query == "" || start < 0 || limit < 1 || limit > 24 || len(related) > 180 {
			return errors.New("expect a literal query, --offset >= 0 and --limit 1-24")
		}
		if err := v.validate(); err != nil {
			return err
		}
		client, machine := get()
		rows, _, err := client.List(ctx, store.SessionQuery{})
		if err != nil {
			return err
		}
		dir, err := session.PrepareStateDir(session.Options{StateDir: opts.state})
		if err != nil {
			return err
		}
		allowed := map[store.Ref]bool{}
		meta := map[store.Ref]store.Session{}
		for _, r := range rows {
			if fleetScopeMatch(r, scope) && r.Machine == machine && !r.Archived && r.Parent == "" && r.Owner == "" && strings.Contains(strings.ToLower(r.Title+" "+r.CWD), strings.ToLower(project)) {
				allowed[r.Ref] = true
				meta[r.Ref] = r
			}
		}
		start = min(start, len(allowed))
		// Stop scanning the event store as soon as this page and one lookahead match exist.
		candidates, err := local.ChatRefs(ctx, dir, machine, v.query, allowed, start+limit+1)
		if err != nil {
			return err
		}
		start = min(start, len(candidates))
		end := min(start+limit, len(candidates))
		page := candidates[start:end]
		hits := make([]map[string]any, len(page))
		failed := make([]bool, len(page))
		fleet.InspectChats(ctx, client, page, func(i int, tr store.Transcript, err error) {
			if err != nil {
				failed[i] = true
				return
			}
			hits[i] = searchEvidence(v, meta[page[i]], tr, related)
		})
		out := []map[string]any{}
		gaps := 0
		for i, h := range hits {
			if failed[i] {
				gaps++
			}
			if h != nil {
				out = append(out, h)
			}
		}
		var next any
		if end < len(candidates) {
			next = end
		}
		if !opts.json {
			return printFleetSearch(cmd.OutOrStdout(), out, len(page), gaps, next)
		}
		return output(map[string]any{"day": v.day, "role": v.role, "session_scope": scope, "scope": "local index, Gateway verified, unarchived", "sessions": out, "scanned": len(page), "candidatesAtLeast": len(candidates), "gaps": gaps, "partial": true, "next": next}, opts, cmd.OutOrStdout())
	}}
	cmd.Flags().StringVar(&scope, "scope", "all", "main, subagents or all")
	cmd.Flags().StringVar(&day, "day", "", "match message time: today, yesterday or YYYY-MM-DD")
	cmd.Flags().StringVar(&role, "role", "", "match user or assistant messages")
	cmd.Flags().StringVar(&project, "project", "", "title or directory substring")
	cmd.Flags().StringVar(&related, "related", "", "also extract matches for another term in verified conversations")
	cmd.Flags().IntVar(&start, "offset", 0, "resume from next")
	cmd.Flags().IntVar(&limit, "limit", 12, "maximum candidate sessions to inspect (1-24)")
	return cmd
}

func searchEvidence(v fleetReadOptions, r store.Session, tr store.Transcript, related string) map[string]any {
	if r.Engine == "codex" && generatedReview(tr) {
		return nil
	}
	first := v.result(r.Ref, tr)
	if first["total"].(int) == 0 {
		return nil
	}
	h := map[string]any{"ref": r.Ref.String(), "title": r.Title, "messages": first["messages"], "matches": first["total"]}
	if related != "" {
		needle := strings.ToLower(v.query)
		v.query = related
		v.limit = 100
		second := v.result(r.Ref, tr)
		// Prefer excerpts in which both terms occur, without interpreting intent.
		rows := second["messages"].([]fleetMessage)
		slices.SortStableFunc(rows, func(a, b fleetMessage) int {
			score := func(m fleetMessage) int {
				if strings.Contains(strings.ToLower(m.Text), needle) {
					return 0
				}
				if !m.Clipped {
					return 1
				}
				return 2
			}
			return cmp.Compare(score(a), score(b))
		})
		h["related"] = rows[:min(len(rows), 4)]
		h["relatedCount"] = second["total"]
	}
	return h
}

// An approval transcript can contain copies of prior discussions with the
// review timestamp. Only suppress machine envelopes, never a title match.
func generatedReview(tr store.Transcript) bool {
	envelope := false
	for _, e := range tr.Events {
		if e.Type != "user" || e.Text == "" {
			continue
		}
		switch {
		case strings.HasPrefix(e.Text, "The following is the Codex agent history whose request action you are assessing."), strings.HasPrefix(e.Text, "The following is the Codex agent history added since your last approval assessment."), strings.HasPrefix(e.Text, "This is a private memory review of the most recent "):
			envelope = true
		case strings.HasPrefix(e.Text, "\n[") && (strings.Contains(e.Text, "] assistant: ") || strings.Contains(e.Text, "] tool ") || strings.Contains(e.Text, "] user: ")):
		default:
			return false
		}
	}
	return envelope
}
