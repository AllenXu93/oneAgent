//go:build darwin || linux

package gateway

import (
	"net/http"

	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/store"
)

func (g *Gateway) childAgents(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseRef(r)
	if err != nil {
		return err
	}
	if _, err = fleet.Get(r.Context(), g.store, ref); err != nil {
		return notFound(err)
	}
	children, _, err := g.querySessions(r.Context(), store.SessionQuery{
		Machine: ref.Machine, Engine: ref.Engine, ParentThreadID: ref.NativeID,
	})
	if err != nil {
		return err
	}
	allowed := make([]store.Session, 0, len(children))
	for _, child := range children {
		if child.NativeID != ref.NativeID {
			allowed = append(allowed, child)
		}
	}
	writeJSON(w, http.StatusOK, allowed)
	return nil
}
