//go:build darwin || linux

package cli

import (
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

type fleetReadOptions struct {
	query, turn, day, role string
	limit, offset, chars   int
	page, tail, brief      bool
}

func (o fleetReadOptions) validate() error {
	if o.day != "" {
		if _, err := time.Parse(time.DateOnly, o.day); err != nil {
			return err
		}
	}
	if o.role != "" && o.role != "user" && o.role != "assistant" {
		return errors.New("--role requires user or assistant")
	}
	if o.limit < 1 || o.limit > 100 || o.offset < 0 {
		return errors.New("expect non-negative --offset, --limit 1-100")
	}
	if o.chars != 0 && (o.chars < 80 || o.chars > 6000) {
		return errors.New("--chars must be 80-6000")
	}
	if n := utf8.RuneCountInString(o.query); n > 512 || o.chars > 0 && n > o.chars {
		return errors.New("query must fit the excerpt and be at most 512 characters")
	}
	return nil
}

type fleetMessage struct {
	Index   int    `json:"index"`
	Role    string `json:"role"`
	TS      string `json:"ts"`
	Turn    string `json:"turn_id"`
	Text    string `json:"text"`
	Clipped bool   `json:"clipped"`
	Final   bool   `json:"final_answer,omitempty"`
}

// excerpt preserves the matching runes, even when the match occurs near
// the end of a long multilingual answer. The input position counts runes.
func excerpt(text string, pos, width, chars int) (string, bool) {
	if chars == 0 || utf8.RuneCountInString(text) <= chars {
		return text, false
	}
	runes := []rune(text)
	start := max(0, min(pos-(chars-width)/2, len(runes)-chars))
	return string(runes[start : start+chars]), true
}

func (o fleetReadOptions) result(ref store.Ref, tr store.Transcript) map[string]any {
	needle := strings.ToLower(o.query)
	width := utf8.RuneCountInString(needle)
	type match struct{ idx, event, pos int }
	var rows []match
	n, missing := 0, 0
	for i, event := range tr.Events {
		if (event.Type != engine.TypeUser && event.Type != engine.TypeAssistant) || event.Text == "" {
			continue
		}
		idx := n
		n++
		if (o.turn != "" && event.TurnID != o.turn) || (o.role != "" && string(event.Type) != o.role) {
			continue
		}
		if o.day != "" {
			if event.Time.IsZero() {
				missing++
				continue
			}
			if event.Time.Local().Format(time.DateOnly) != o.day {
				continue
			}
		}
		pos := 0
		if needle != "" {
			lower := strings.ToLower(event.Text)
			at := strings.Index(lower, needle)
			if at < 0 {
				continue
			}
			pos = utf8.RuneCountInString(lower[:at])
		}
		rows = append(rows, match{idx, i, pos})
	}
	total := len(rows)
	var next any
	if o.brief {
		first, last, reply := -1, -1, -1
		for i, m := range rows {
			if tr.Events[m.event].Type == engine.TypeUser {
				if first < 0 {
					first = i
				}
				last = i
			} else {
				reply = i
			}
		}
		sample := make([]match, 0, 3)
		for i, m := range rows {
			if i == first || i == last || i == reply {
				sample = append(sample, m)
			}
		}
		rows = sample
	} else if o.page || o.tail {
		start := min(total, o.offset)
		end := start + min(total-start, o.limit)
		if end < total {
			next = end
		}
		if o.tail {
			start, end = total-end, total-start
		}
		rows = rows[start:end]
	} else if total > o.limit {
		first := min(2, o.limit)
		next = first
		rows = append(rows[:first], rows[total-o.limit+first:]...)
	}
	items := make([]fleetMessage, 0, len(rows))
	partial := tr.HasEarlier || total > len(rows) || missing > 0
	for _, row := range rows {
		e := tr.Events[row.event]
		body, clipped := excerpt(e.Text, row.pos, width, o.chars)
		if o.brief && clipped && o.query == "" {
			runes := []rune(e.Text)
			// Preserve both the request/answer and any final qualifications.
			body = string(runes[:(o.chars-1)/2]) + "…" + string(runes[len(runes)-o.chars/2:])
		}
		partial = partial || clipped
		items = append(items, fleetMessage{Index: row.idx, Role: string(e.Type), TS: localStamp(&e.Time), Turn: e.TurnID, Text: body, Clipped: clipped, Final: e.Type == engine.TypeAssistant && ref.Engine == "codex" && strings.HasPrefix(e.NativeMessageID, "codex-turn:")})
	}
	mode := "sample"
	switch {
	case o.brief:
		mode = "brief"
	case o.tail:
		mode = "tail"
	case o.page:
		mode = "page"
	}
	result := map[string]any{"mode": mode, "ref": ref.String(), "status": tr.Status, "day": o.day, "role": o.role, "basis": "message.ts", "missing_time": missing, "messages": items, "total": total, "next": next, "tail": o.tail, "partial": partial, "scanned": n, "has_earlier": tr.HasEarlier}
	if o.brief {
		// A later user message must never be answered with a previous turn's reply.
		result["last_role"] = ""
		if len(items) > 0 {
			result["last_role"] = items[len(items)-1].Role
		}
	}
	return result
}

var fleetUUID = regexp.MustCompile("(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

func fleetSessionMatch(r store.Session, q string) bool {
	if q == "" || r.Ref.String() == q || r.NativeID == q || strings.Contains(strings.ToLower(r.Title), strings.ToLower(q)) {
		return true
	}
	// Never pad a short ID to invent a ref. Return all candidates on a collision.
	if len(q) < 8 || len(q) > 36 || !fleetUUID.MatchString(r.NativeID) {
		return false
	}
	id := r.NativeID
	if !strings.Contains(q, "-") {
		id = strings.ReplaceAll(id, "-", "")
	}
	return strings.HasPrefix(strings.ToLower(id), strings.ToLower(q))
}
