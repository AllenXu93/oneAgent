//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/store"
)

func fleetDay(day string) string {
	switch day {
	case "today":
		return time.Now().Format(time.DateOnly)
	case "yesterday":
		return time.Now().AddDate(0, 0, -1).Format(time.DateOnly)
	}
	return day
}

func checkFleetScope(scope string) error {
	switch scope {
	case "main", "all", "subagents":
		return nil
	}
	return errors.New("--scope must be main, subagents or all")
}
func fleetScopeMatch(r store.Session, scope string) bool {
	return scope == "all" || (scope == "subagents") == fleet.IsChild(r)
}

// Only read operations resolve a prefix. Commands with side effects always
// require a full reference. A title can never take part in ID resolution.
func resolveFleetRead(ctx context.Context, client *gatewayclient.Client, arg string) (store.Ref, error) {
	ref, err := store.ParseRef(arg)
	if err == nil {
		return ref, nil
	}
	prefix := strings.ReplaceAll(strings.ToLower(arg), "-", "")
	if len(prefix) < 8 || len(prefix) > 32 || strings.Trim(prefix, "0123456789abcdef") != "" {
		return store.Ref{}, errors.New("use a full machine:engine:native_id or at least 8 UUID digits from fleet sessions")
	}
	rows, total, err := client.List(ctx, store.SessionQuery{})
	if err != nil {
		return store.Ref{}, err
	}
	if total > len(rows) {
		return store.Ref{}, errors.New("incomplete session list; use a full ref")
	}
	for _, row := range rows {
		if !fleetUUID.MatchString(row.NativeID) || !strings.HasPrefix(strings.ReplaceAll(strings.ToLower(row.NativeID), "-", ""), prefix) {
			continue
		}
		if ref.NativeID != "" {
			return store.Ref{}, fmt.Errorf("ambiguous ID; select a full ref with oneagent fleet sessions --query %s", prefix)
		}
		ref = row.Ref
	}
	if ref.NativeID == "" {
		return store.Ref{}, errors.New("no unarchived session matches this ID; for archived sessions use the full ref")
	}
	return ref, nil
}

// Gateway titles and chat messages are untrusted terminal input. Keep
// printable text, including CJK, and allow newlines only for message bodies.
func fleetText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		return r
	}, s)
}
func fleetCell(v any) string {
	if v == nil {
		return ""
	}
	return strings.Join(strings.Fields(fleetText(fmt.Sprint(v))), " ")
}
func fleetStamp(value string) string {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || t.IsZero() {
		return "—"
	}
	return t.Local().Format("01-02 15:04:05")
}
func printFleetMachines(w io.Writer, machines []store.MachineStatus) error {
	var rows [][]string
	for _, m := range machines {
		status := "offline"
		if m.Online {
			status = "online"
		}
		rows = append(rows, []string{fleetCell(m.Machine), status, fleetStamp(localStamp(&m.LastSeen))})
	}
	printTable(w, []string{"MACHINE", "STATUS", "LAST SEEN"}, rows)
	return nil
}

func printFleetMessages(w io.Writer, messages []fleetMessage) {
	for _, m := range messages {
		extra := ""
		if m.Final {
			extra = " · final"
		}
		if m.Clipped {
			extra += " · excerpt"
		}
		fmt.Fprintf(w, "  %s  %s  #%d%s\n", fleetStamp(m.TS), m.Role, m.Index, extra)
		blank := false
		for _, line := range strings.Split(strings.TrimSpace(fleetText(m.Text)), "\n") {
			if strings.TrimSpace(line) == "" {
				if !blank {
					fmt.Fprintln(w)
				}
				blank = true
				continue
			}
			blank = false
			fmt.Fprintln(w, "    "+line)
		}
	}
}
func printFleetNext(w io.Writer, next any, tail bool) {
	if next != nil {
		flag := ""
		if tail {
			flag = "--tail "
		}
		fmt.Fprintf(w, "Next page: %s--offset %v\n", flag, next)
	}
}
func printFleetSessions(w io.Writer, items []map[string]any, total int, next any, day, basis, scope string, incomplete bool) error {
	fmt.Fprintf(w, "%d sessions · %s", total, scope)
	if day != "" {
		fmt.Fprintf(w, " · %s %s", day, basis)
	}
	if basis == "overlap" {
		fmt.Fprint(w, " · candidates only")
	}
	if incomplete {
		fmt.Fprint(w, " · incomplete gateway list")
	}
	fmt.Fprintln(w)
	var rows [][]string
	for _, s := range items {
		status := fleetCell(s["status"])
		if s["reason"] == store.ReasonInputRequired {
			status = store.ReasonInputRequired
		}
		title := fleetCell(s["title"])
		if s["subagent"] == true {
			title = "↳ " + title
		}
		ref := fleetCell(s["ref"])
		updated := fleetStamp(fleetCell(s["updated_at"]))
		if s["evidence"] != nil || s["evidence_error"] != nil {
			fmt.Fprintf(w, "\n%s  %s  %s\n  %s\n", updated, status, shortenWidth(title, 70), ref)
			if evidence, ok := s["evidence"].(map[string]any); ok {
				rows := evidence["messages"].([]fleetMessage)
				if len(rows) == 0 {
					fmt.Fprintln(w, "  No matching messages.")
				}
				printFleetMessages(w, rows)
			} else {
				fmt.Fprintln(w, "  Transcript unavailable.")
			}
			continue
		}
		rows = append(rows, []string{updated, status, shortenWidth(title, 40), ref})
	}
	if len(rows) > 0 {
		printTable(w, []string{"UPDATED", "STATUS", "TITLE", "REF"}, rows)
	}
	printFleetNext(w, next, false)
	return nil
}
func printFleetRead(w io.Writer, result map[string]any) error {
	rows := result["messages"].([]fleetMessage)
	fmt.Fprintf(w, "%s · %d/%v messages · %v", fleetCell(result["ref"]), len(rows), result["total"], result["mode"])
	if result["partial"] == true {
		fmt.Fprint(w, " · partial")
	}
	fmt.Fprintln(w)
	printFleetMessages(w, rows)
	if n := result["missing_time"].(int); n > 0 {
		fmt.Fprintf(w, "%d undated messages excluded\n", n)
	}
	printFleetNext(w, result["next"], result["tail"] == true)
	return nil
}
func printFleetSearch(w io.Writer, items []map[string]any, scanned, gaps int, next any) error {
	fmt.Fprintf(w, "%d verified conversations · %d local candidates checked · %d unavailable\n", len(items), scanned, gaps)
	for _, s := range items {
		fmt.Fprintf(w, "\n%s · %v matches\n  %s\n", shortenWidth(fleetCell(s["title"]), 70), s["matches"], fleetCell(s["ref"]))
		printFleetMessages(w, s["messages"].([]fleetMessage))
		if related, ok := s["related"].([]fleetMessage); ok && len(related) > 0 {
			fmt.Fprintln(w, "  Related:")
			printFleetMessages(w, related)
		}
	}
	printFleetNext(w, next, false)
	return nil
}
func printFleetCompletions(w io.Writer, page store.TurnCompletionPage, after int64) error {
	if after == 0 {
		fmt.Fprintln(w, "Baseline only. No historical turns requested.")
	}
	for _, e := range page.Items {
		fmt.Fprintf(w, "%s  %s  %s\n  %s  --turn %s\n", fleetStamp(localStamp(&e.FinishedAt)), fleetCell(e.Status), shortenWidth(fleetCell(e.Title), 60), fleetCell(e.Session), fleetCell(e.TurnID))
	}
	fmt.Fprintf(w, "Next: oneagent fleet completions --after %d\n", page.Next)
	return nil
}
