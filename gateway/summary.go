//go:build darwin || linux

package gateway

import (
	"errors"
	"net/http"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// A folded history page is independent of the live event watch. Its cursor
// identifies a turn, even when one turn spans the entire live window.
func (g *Gateway) foldedHistory(w http.ResponseWriter, r *http.Request, p fleet.ReadParams) error {
	if p.After != 0 || p.Tail > 50 {
		return badRequest("invalid turn window")
	}
	ctx := r.Context()
	row, err := g.store.GetSession(ctx, p.Ref)
	if err != nil {
		return err
	}
	if p.View == session.ViewTurn {
		key := r.URL.Query().Get("turn_key")
		if key == "" || p.Before != 0 || p.Tail != 0 {
			return badRequest("turn requires a turn_key without pagination")
		}
		turn, err := g.readStoredTurn(ctx, p.Ref, key, row.Model, row.Effort)
		if errors.Is(err, store.ErrTurnNotFound) {
			return statusError{http.StatusNotFound, err}
		}
		if err != nil {
			return err
		}
		displayTurn(p.Ref.Engine, turn)
		writeJSON(w, http.StatusOK, store.Transcript{Session: row.Address, Status: row.Status, Turn: turn})
		return nil
	}
	reader, ok := g.store.(store.TurnWindowReader)
	if !ok {
		return statusError{http.StatusNotImplemented, errors.New("turn windows unavailable")}
	}
	if p.Tail == 0 {
		p.Tail = 20
	}
	page, err := reader.ReadTurnWindow(ctx, p.Ref, p.Before, p.Tail)
	if errors.Is(err, store.ErrHistoryCursor) {
		return statusError{http.StatusConflict, err}
	}
	if err != nil {
		return err
	}
	page.Session, page.Status = row.Address, row.Status
	turns := turnview.Build(engine.CanonicalizeWindow(page.Events), row.Model, row.Effort)
	ordered := boolParam(r.URL.Query().Get("ordered"))
	page.Ordered = ordered
	if ordered || boolParam(r.URL.Query().Get("include_replies")) {
		page.Turns = turnview.ConversationPage(turns, p.Ref.Engine, !ordered)
		if len(page.Turns) < len(turns) {
			order := page.Turns[0].Order
			cursor := page.TurnCursors[order]
			if cursor == 0 || cursor == p.Before {
				return statusError{http.StatusConflict, store.ErrHistoryCursor}
			}
			page.HasEarlier, page.Previous = true, cursor
			kept := page.Events[:0]
			for _, event := range page.Events {
				if event.TurnOrder >= order {
					kept = append(kept, event)
				}
			}
			page.Events = kept
		}
	} else {
		page.Turns = turnview.SummarizePage(turns, p.Before == 0, 0)
	}
	if !ordered {
		displayRows(p.Ref.Engine, page.Turns)
	}
	page.ResultSummaries = g.historyResults(ctx, p.Ref, page.Events)
	page.Events = nil
	writeJSON(w, http.StatusOK, page)
	return nil
}

func displayTurn(id string, turn *turnview.Turn) {
	if turn == nil {
		return
	}
	for _, b := range turn.Blocks {
		if b.Kind == turnview.BlockUser {
			b.UserDisplay = engine.DisplayPrompt(id, b.Text, b.Parts)
		}
	}
}

func displayRows(id string, rows []turnview.TurnView) {
	for i := range rows {
		row := &rows[i]
		row.UserDisplay = engine.DisplayPrompt(id, row.User, row.UserParts)
		for j := range row.Steers {
			s := &row.Steers[j]
			s.UserDisplay = engine.DisplayPrompt(id, s.Text, s.Parts)
		}
	}
}
