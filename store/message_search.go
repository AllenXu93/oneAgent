package store

import (
	"context"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/engine"
)

// MessageQuery pages over stored events by descending transport ID. This
// cursor is independent of transcript positions and can span many machines.
type MessageQuery struct {
	Text, Machine, Engine string
	Machines              []string
	Before                int64
	Limit                 int
}

func (q MessageQuery) UpperBound() int64 {
	if q.Before == 0 {
		return math.MaxInt64
	}
	return q.Before
}

type MessageSearcher interface {
	SearchMessages(context.Context, MessageQuery) (MessagePage, error)
}

type MessageMatch struct {
	ID      int64     `json:"id,string"`
	Session Session   `json:"session"`
	Role    string    `json:"role"`
	Time    time.Time `json:"ts"`
	Before  string    `json:"before"`
	Match   string    `json:"match"`
	After   string    `json:"after"`
}

// MessagePage contains visible matches in a bounded batch of candidates.
// Next resumes after the last inspected candidate, including hidden ones.
type MessagePage struct {
	Hits []MessageMatch `json:"hits"`
	Next int64          `json:"-"`
}

// Database substring checks are only a prefilter. Check the visible text
// again after removing task context and keep only a bounded UTF-8 excerpt.
func (q MessageQuery) Matcher() func(*MessagePage, MessageMatch, string) {
	pattern := regexp.MustCompile("(?i)" + regexp.QuoteMeta(q.Text))
	return func(page *MessagePage, hit MessageMatch, text string) {
		hit.Role = engine.NormalizeType(hit.Role)
		if hit.Session.Owner != "" || hit.Session.Archived || hit.Session.Parent != "" {
			return
		}
		switch hit.Role {
		case engine.TypeUser:
			text = engine.StripTaskContext(text)
		case engine.TypeAssistant:
		default:
			return
		}
		loc := pattern.FindStringIndex(text)
		if loc == nil {
			return
		}
		i, j := loc[0], loc[1]
		for n := 0; n < 160 && i > 0; n++ {
			_, size := utf8.DecodeLastRuneInString(text[:i])
			i -= size
		}
		for n := 0; n < 320 && j < len(text); n++ {
			_, size := utf8.DecodeRuneInString(text[j:])
			j += size
		}
		hit.Before = strings.Clone(text[i:loc[0]])
		hit.Match = strings.Clone(text[loc[0]:loc[1]])
		hit.After = strings.Clone(text[loc[1]:j])
		if i > 0 {
			hit.Before = "…" + hit.Before
		}
		if j < len(text) {
			hit.After += "…"
		}
		page.Hits = append(page.Hits, hit)
	}
}
