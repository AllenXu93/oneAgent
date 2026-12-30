package view

import (
	"fmt"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
)

// An unqualified native ID belongs to its source machine when possible.
// Never let session list order decide between copies on different hosts.
func (a *App) sessionLinkTarget(origin model.Session, d engine.SessionLink) (string, bool) {
	var key string
	best := 0
	for _, s := range a.sessions {
		if d.Engine != "" && d.Engine != s.Engine || d.Machine != "" && d.Machine != s.Machine {
			continue
		}
		score := 0
		switch {
		case d.ID == s.Key || s.NativeID != "" && d.ID == s.Machine+":"+s.Engine+":"+s.NativeID:
			score = 3
		case d.ID == s.NativeID || d.ID == s.ManagedID || s.NativeID != "" && d.ID == s.Engine+":"+s.NativeID:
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
	d, ok := engine.ParseSessionLink(raw)
	if !ok {
		return false
	}
	key, ok := a.sessionLinkTarget(origin, d)
	if !ok {
		a.sidebarResult("打开会话", fmt.Errorf("无法唯一定位会话 %s，请检查机器和会话 ID", d.ID))
		a.invalidate()
		return true
	}
	a.sidebarResult("打开会话", nil)
	if d.Turn != "" {
		a.openCompletion(source.TurnCompletion{Session: key, TurnID: d.Turn})
	} else if !a.openTab(key, switchNewTab) {
		a.openSession(key)
	}
	return true
}
