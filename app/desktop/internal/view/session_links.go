package view

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
)

// Only link session destinations, never arbitrary commands in a CLI URL.
var sessionURL = regexp.MustCompile(`\b(?:codex|claude|pi|agy|antigravity|grok|oneagent)://(?:threads?|sessions?|conversations?)[/?][A-Za-z0-9_.~:/%?&=+#-]+`)

type sessionDestination struct {
	engine, machine, id, turn string
}

func parseSessionLink(raw string) (sessionDestination, bool) {
	var d sessionDestination
	if !strings.Contains(raw, "://") {
		return d, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return d, false
	}
	switch u.Scheme {
	case "codex", "claude", "pi", "agy", "grok":
		d.engine = u.Scheme
	case "antigravity":
		d.engine = "agy"
	case "oneagent":
	default:
		return d, false
	}
	switch u.Host {
	case "thread", "threads", "session", "sessions", "conversation", "conversations":
	default:
		return d, false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return d, false
	}
	d.id = strings.TrimPrefix(u.Path, "/")
	if d.id == "" {
		d.id = q.Get("session")
	}
	if d.id == "" {
		d.id = q.Get("id")
	}
	if d.id == "" || strings.ContainsAny(d.id, "/\\\x00\r\n\t ") {
		return d, false
	}
	d.turn = q.Get("turn")
	if d.turn == "" {
		d.turn = q.Get("turnId")
	}
	if d.turn == "" {
		d.turn = strings.TrimPrefix(u.Fragment, "turn=")
	}
	d.machine = q.Get("machine")
	if u.Scheme == "oneagent" {
		d.engine = q.Get("engine")
	}
	return d, true
}

// An unqualified native ID belongs to its source machine when possible.
// Never let session list order decide between copies on different hosts.
func (a *App) sessionLinkTarget(origin model.Session, d sessionDestination) (string, bool) {
	var key string
	best := 0
	for _, s := range a.sessions {
		if d.engine != "" && d.engine != s.Engine || d.machine != "" && d.machine != s.Machine {
			continue
		}
		score := 0
		switch {
		case d.id == s.Key || s.NativeID != "" && d.id == s.Machine+":"+s.Engine+":"+s.NativeID:
			score = 3
		case d.id == s.NativeID || d.id == s.ManagedID || s.NativeID != "" && d.id == s.Engine+":"+s.NativeID:
			score = 1
			if origin.Machine != "" && s.Machine == origin.Machine || origin.Machine == "" && !origin.Remote && !s.Remote {
				score = 2
			}
		default:
			continue
		}
		if score > best {
			key, best = s.Key, score
		} else if score == best && key != s.Key {
			key = ""
		}
	}
	return key, key != ""
}

func (a *App) openSessionLink(origin model.Session, raw string) bool {
	d, ok := parseSessionLink(raw)
	if !ok {
		return false
	}
	key, ok := a.sessionLinkTarget(origin, d)
	if !ok {
		a.sidebarResult("打开会话", fmt.Errorf("无法唯一定位会话 %s，请检查机器和会话 ID", d.id))
		a.invalidate()
		return true
	}
	a.sidebarResult("打开会话", nil)
	if d.turn != "" {
		a.openCompletion(source.TurnCompletion{Session: key, TurnID: d.turn})
	} else if !a.openTab(key, switchNewTab) {
		a.openSession(key)
	}
	return true
}
