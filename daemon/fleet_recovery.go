//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// A window can outlive the daemon. Recover a cold local route from the same
// rows as the list, never from a guessed ID or a remote key. Do not repopulate
// the shared cache with a snapshot that could race a newer feed update.
func (f *Fleet) controlRow(ctx context.Context, key string) (fleetRoute, store.Session, bool) {
	r, row, ok := f.lookup(key)
	if ok {
		return r, row, true
	}
	return f.freshLocalRow(ctx, key)
}

func (f *Fleet) controlRoute(ctx context.Context, key string) (fleetRoute, bool) {
	if r, ok := f.route(key); ok {
		return r, true
	}
	r, _, ok := f.freshLocalRow(ctx, key)
	return r, ok
}

func (f *Fleet) freshLocalRow(ctx context.Context, key string) (fleetRoute, store.Session, bool) {
	if f.manager == nil || f.db == nil || key == "" || strings.HasPrefix(key, "r:") || ctx.Err() != nil {
		return fleetRoute{}, store.Session{}, false
	}
	var refs []store.Ref
	if engine, native, ok := strings.Cut(key, ":"); ok {
		if engine == "" || native == "" {
			return fleetRoute{}, store.Session{}, false
		}
		refs = []store.Ref{{Engine: engine, NativeID: native}}
	} else {
		run, err := f.manager.Get(ctx, key)
		if err != nil {
			return fleetRoute{}, store.Session{}, false
		}
		if run.NativeID != "" {
			refs = []store.Ref{{Engine: run.Engine, NativeID: run.NativeID}}
		}
	}
	rows, err := f.buildLocalRows(ctx, refs)
	if err != nil || ctx.Err() != nil {
		return fleetRoute{}, store.Session{}, false
	}
	var match store.Session
	var route fleetRoute
	found := false
	for _, row := range rows {
		k, r := fleetKey(row, f.cfg.Machine)
		if k != key || r.kind == fleetRemote || row.Parent != "" || row.CWD == "" {
			continue
		}
		if found {
			return fleetRoute{}, store.Session{}, false
		}
		match, route, found = row, r, true
	}
	return route, match, found
}

// Reconcile a newly assigned native ID without silently redirecting a review
// to another session or checkout. Older clients only supply the cached route.
func (f *Fleet) reviewSession(ctx context.Context, key string, route fleetRoute, expected *daemonapi.ReviewTarget) (session.Session, error) {
	s, err := f.manager.Get(ctx, route.managed)
	if err != nil {
		return session.Session{}, err
	}
	if s.CWD != route.cwd || s.NativeID != route.native || s.Engine != route.engine {
		fresh, _, ok := f.freshLocalRow(ctx, key)
		f.invalidateLocalRows()
		f.bus.PublishList()
		if !ok || fresh.kind != fleetManaged || fresh.managed != s.ID || fresh.engine != s.Engine || fresh.native != s.NativeID || fresh.cwd != s.CWD {
			return session.Session{}, errors.New("无法确认评审会话，已请求更新列表，请重新选择会话")
		}
	}
	if expected == nil {
		expected = &daemonapi.ReviewTarget{}
	}
	native, cwd := firstNonEmpty(expected.NativeID, route.native), firstNonEmpty(expected.CWD, route.cwd)
	if s.Engine != route.engine || (expected.ManagedID != "" && expected.ManagedID != s.ID) || (native != "" && native != s.NativeID) {
		return session.Session{}, errors.New("所选会话身份已变化，请重新选择评审会话")
	}
	if cwd != "" && cwd != s.CWD {
		return session.Session{}, fmt.Errorf("评审目录已从 %s 变为 %s，请核对目录后重新发起", cwd, s.CWD)
	}
	return s, nil
}
