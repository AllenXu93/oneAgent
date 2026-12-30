//go:build darwin || linux

package fleet

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// For older Gateways the managed status can still refer to a previous
// attempt after the same conversation has been resumed by a native client.
func ObservedSession(s store.Session, now time.Time) store.Session {
	if s.Status == store.StatusCompleted && s.State != "" {
		s.Status = store.CollectedStatus(s.State, s.Updated, now)
		s.IncompleteReason = store.CollectedReason(s.State, s.Updated, now)
	}
	return s
}

func IsChild(s store.Session) bool {
	return s.ParentThreadID != "" || s.Parent != "" || (s.AgentPath != "" && s.AgentPath != "/root")
}

// InspectChats visits only the references selected by the caller. Each
// callback owns one result slot; the same transcript is never shared.
func InspectChats(ctx context.Context, client interface {
	Read(context.Context, ReadParams) (store.Transcript, error)
}, refs []store.Ref, visit func(int, store.Transcript, error)) {
	var wg sync.WaitGroup
	const parallel = 4
	for worker := 0; worker < min(parallel, len(refs)); worker++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for ; i < len(refs); i += parallel {
				ref := refs[i]
				readCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				tr, err := client.Read(readCtx, ReadParams{Ref: ref, View: session.ViewChat})
				cancel()
				if err == nil && tr.Session != "" && tr.Session != ref.String() {
					err = errors.New("transcript session mismatch")
				}
				if err != nil {
					tr = store.Transcript{}
				}
				visit(i, tr, err)
			}
		}(worker)
	}
	wg.Wait()
}
