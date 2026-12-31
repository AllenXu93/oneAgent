//go:build darwin || linux

package gateway

import (
	"net/http"

	"github.com/AllenXu93/oneAgent/pkg/pullreview"
	"github.com/AllenXu93/oneAgent/store"
)

func (g *Gateway) registerPullReview() {
	g.mux.Handle("POST /v1/sessions/{ref}/pull-requests", g.guard(true, g.pullReview))
}

func (g *Gateway) pullReview(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.resultRef(r)
	if err != nil {
		return err
	}
	if err := checkControlRef(ref); err != nil {
		return err
	}
	var req pullreview.Request
	if err = decodeLimit(r, &req, 32<<10); err != nil {
		return err
	}
	if err = req.Validate(); err != nil {
		return badRequest("%v", err)
	}
	// Forward only the registered session ref and the typed operation. The daemon
	// derives the GitHub repo from that session's origin using its own credentials.
	result, err := g.dispatchCommand(r, ref.Machine, store.Command{
		Kind: "pull_review", Engine: ref.Engine, NativeID: ref.NativeID, PullRequest: &req,
	})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, result)
	return nil
}
