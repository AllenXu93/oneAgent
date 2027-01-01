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
	i, ok := engine.ResolveSessionLink(engine.SessionTarget{Machine: origin.Machine, Remote: origin.Remote}, d, a.sessions, func(s model.Session) engine.SessionTarget {
		return engine.SessionTarget{Key: s.Key, Machine: s.Machine, Engine: s.Engine, NativeID: s.NativeID, ManagedID: s.ManagedID, Remote: s.Remote}
	})
	if !ok {
		return "", false
	}
	return a.sessions[i].Key, true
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
