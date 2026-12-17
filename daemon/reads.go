//go:build darwin || linux

package daemon

import (
	"context"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

// readBackend is the gateway client part that shares read marks. A test
// substitute that only lists sessions does not implement it.
type readBackend interface {
	MarkReads(ctx context.Context, marks map[string]time.Time) error
}

// MarkRead shares read marks with the gateway, keyed as a window names its
// rows. A key whose route is unknown, or a collected session without a native
// ID, is skipped: the gateway can only name sessions by ref.
func (f *Fleet) MarkRead(ctx context.Context, marks map[string]time.Time) error {
	backend, ok := f.remoteClient().(readBackend)
	if !ok || len(marks) == 0 {
		return nil
	}
	refs := make(map[string]time.Time, len(marks))
	for key, at := range marks {
		r, found := f.route(key)
		if !found || r.machine == "" || r.engine == "" || r.native == "" || at.IsZero() {
			continue
		}
		ref := store.Ref{Machine: r.machine, Engine: r.engine, NativeID: r.native}
		refs[ref.String()] = at
	}
	if len(refs) == 0 {
		return nil
	}
	return backend.MarkReads(ctx, refs)
}

// applyGatewayReadMarks puts the read marks the gateway holds for this
// machine's sessions onto the local rows. The gateway's list carries this
// machine's rows too, so a session read on the phone shows read in a window
// without waiting for the next local upload.
func (f *Fleet) applyGatewayReadMarks(rows []store.Session) {
	f.remoteMu.RLock()
	if !f.remoteSynced || len(f.remoteRows) == 0 {
		f.remoteMu.RUnlock()
		return
	}
	marks := make(map[string]store.Session)
	for _, row := range f.remoteRows {
		if row.Machine == f.cfg.Machine && row.NativeID != "" {
			marks[row.Engine+":"+row.NativeID] = row
		}
	}
	f.remoteMu.RUnlock()
	for i := range rows {
		if rows[i].NativeID == "" {
			continue
		}
		if mark, found := marks[rows[i].Engine+":"+rows[i].NativeID]; found {
			rows[i].SessionFlags = mark.SessionFlags
			if mark.ReadAt.After(rows[i].ReadAt) {
				rows[i].ReadAt = mark.ReadAt
			}
		}
	}
}
