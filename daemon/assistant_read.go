//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/store"
)

// Private read adapter for the bundled oneAgent skill. Workspace is supplied
// by trusted profile storage, never by the model's query arguments.
type assistantRead struct {
	Machines bool
	CWD      string
	All      bool
	Ref      string
	Events   bool
	Tail     int
}

func (d *daemon) assistantRead(ctx context.Context, p assistantRead) (any, error) {
	if p.Machines {
		if p.All {
			return d.fleet.Machines(ctx)
		}
		return []FleetMachine{{Name: d.cfg.Machine, Local: true, Online: true}}, nil
	}
	if !p.All {
		if p.CWD == "" {
			return map[string]any{"sessions": []store.Session{}}, nil
		}
		if err := d.validateAssistantDirectory(p.CWD); err != nil {
			return nil, err
		}
	}
	list, err := d.fleet.List(ctx)
	if err != nil {
		return nil, err
	}
	rows := []store.Session{}
	for _, row := range list.Rows {
		if !p.All && (row.Machine != d.cfg.Machine || filepath.Clean(row.CWD) != row.CWD || d.cfg.Excluded(row.CWD) || (row.CWD != p.CWD && !strings.HasPrefix(row.CWD, p.CWD+"/"))) {
			continue
		}
		if p.Ref == "" {
			rows = append(rows, row.Session)
			continue
		}
		if row.Ref.String() != p.Ref {
			continue
		}
		if !p.Events {
			return row.Session, nil
		}
		tr, err := d.fleet.ReadWindow(ctx, row.Key, p.Tail, false)
		if err != nil {
			return nil, err
		}
		tr.Session = p.Ref
		return tr, nil
	}
	if p.Ref != "" {
		return nil, errors.New("会话不存在或不在授权工作目录")
	}
	partial := false
	if p.All && d.fleet.remoteConfigured() {
		d.fleet.remoteMu.RLock()
		partial = !d.fleet.remoteSynced || list.RemoteError != ""
		d.fleet.remoteMu.RUnlock()
	}
	return map[string]any{"sessions": rows, "partial": partial}, nil
}
