//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/streamproto"
	"github.com/AllenXu93/oneAgent/turnresult"
	"github.com/AllenXu93/oneAgent/turnreview"
)

func (g *Gateway) registerTurnResults() {
	g.mux.Handle("POST /v1/attachments", g.guard(true, g.imageUpload))
	g.mux.Handle("POST /v1/sessions/{ref}/turns/{turn}/result", g.guard(false, g.turnResult))
	g.mux.Handle("GET /v1/sessions/{ref}/attachments/{asset}", g.guard(false, g.turnAttachment))
	g.mux.Handle("POST /v1/ingest/attachment", g.guardIngest(g.ingestAttachment))
	g.mux.Handle("POST /v1/ingest/turn-images", g.guardIngest(g.ingestTurnImage))
	g.mux.Handle("POST /v1/ingest/turn-results", g.guardIngest(g.ingestTurnResult))
}

func (g *Gateway) results() (store.TurnResultStore, error) {
	st, ok := g.store.(store.TurnResultStore)
	if !ok {
		return nil, statusError{http.StatusNotImplemented, store.ErrTurnResultsUnavailable}
	}
	return st, nil
}

func imageOwner(r *http.Request) string {
	auth := authOf(r)
	return turnresult.Digest([]byte(auth.Name + "\x00" + auth.Token.Secret))
}

func (g *Gateway) imageUpload(w http.ResponseWriter, r *http.Request) error {
	st, err := g.results()
	if err != nil {
		return err
	}
	var req turnresult.Upload
	r.Body = http.MaxBytesReader(w, r.Body, turnresult.MaxImageJSON)
	if err = decodeLimit(r, &req, turnresult.MaxImageJSON); err != nil {
		return err
	}
	if req.Machine == "" || !g.machineAllowed(req.Machine) {
		return forbidden("machine is not allowed")
	}
	mime, err := turnresult.ImageType(req.Data)
	if err != nil {
		return badRequest("%v", err)
	}
	id := "up_" + turnresult.Digest(req.Data)
	if err = st.PutImageUpload(r.Context(), req.Machine, imageOwner(r), id, turnresult.Content{MIME: mime, Data: req.Data}); err != nil {
		if errors.Is(err, turnresult.ErrUpload) {
			return statusError{http.StatusTooManyRequests, err}
		}
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
	return nil
}

func (g *Gateway) checkAttachments(r *http.Request, command *store.Command, ids []string, requestID string) error {
	if requestID != "" {
		if !turnresult.ValidID(requestID) {
			return badRequest("invalid request_id")
		}
		command.RequestKey = sendRequestKey(r, requestID)
	}
	if len(ids) == 0 {
		return nil
	}
	if len(ids) > turnresult.MaxImages || requestID == "" || len(command.Images) > 0 {
		return badRequest("attachments require request_id, at most %d images and no legacy paths", turnresult.MaxImages)
	}
	if _, err := g.results(); err != nil {
		return err
	}
	owner := imageOwner(r)
	for _, id := range ids {
		if !validUploadID(id) {
			return badRequest("invalid attachment ID")
		}
	}
	command.AttachmentIDs, command.AttachmentOwner = ids, owner
	return nil
}

func validUploadID(id string) bool {
	return len(id) == 67 && strings.HasPrefix(id, "up_") && turnresult.ValidID(id)
}

func (g *Gateway) ingestAttachment(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Machine string `json:"machine"`
		Owner   string `json:"owner"`
		ID      string `json:"id"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := g.checkIngestMachine(r, req.Machine); err != nil {
		return err
	}
	if !validUploadID(req.ID) || !turnresult.ValidID(req.Owner) {
		return badRequest("invalid attachment")
	}
	st, err := g.results()
	if err != nil {
		return err
	}
	data, err := st.GetImageUpload(r.Context(), req.Machine, req.Owner, req.ID)
	if errors.Is(err, turnresult.ErrNotFound) {
		return statusError{http.StatusNotFound, err}
	}
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, data)
	return nil
}

func (g *Gateway) ingestTurnImage(w http.ResponseWriter, r *http.Request) error {
	var req store.TurnImage
	if err := decodeLimit(r, &req, turnresult.MaxImageJSON); err != nil {
		return err
	}
	if err := g.checkIngestMachine(r, req.Ref.Machine); err != nil {
		return err
	}
	if req.Ref.Engine == "" || req.Ref.NativeID == "" || !strings.HasPrefix(req.Asset.ID, "img_") ||
		!turnresult.ValidID(req.Asset.ID) || (req.TurnID != "" && !turnresult.ValidID(req.TurnID)) {
		return badRequest("invalid image occurrence")
	}
	if len(req.Data) > 0 {
		mime, err := turnresult.ImageType(req.Data)
		if err != nil {
			return badRequest("%v", err)
		}
		req.Asset.MIME, req.Asset.Version, req.Asset.Status, req.Asset.Size = mime, turnresult.Digest(req.Data), "ready", int64(len(req.Data))
	} else {
		req.Asset.Status = "missing"
	}
	st, err := g.results()
	if err != nil {
		return err
	}
	if err = st.PutTurnImage(r.Context(), req); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, struct{}{})
	return nil
}

type resultSummaryUpload struct {
	Ref    store.Ref        `json:"ref"`
	Turn   string           `json:"turn_id"`
	Result turnresult.Reply `json:"result"`
}

func (g *Gateway) ingestTurnResult(w http.ResponseWriter, r *http.Request) error {
	var req resultSummaryUpload
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := g.checkIngestMachine(r, req.Ref.Machine); err != nil {
		return err
	}
	if req.Ref.Engine == "" || req.Ref.NativeID == "" || !turnresult.ValidID(req.Turn) ||
		req.Result.Content != nil || len(req.Result.Review.Files) > 0 || req.Result.Review.Patch != nil ||
		len(req.Result.Images) > turnresult.MaxAssets || len(req.Result.Artifacts) > turnresult.MaxAssets {
		return badRequest("invalid turn result summary")
	}
	st, err := g.results()
	if err != nil {
		return err
	}
	if err = st.PutTurnSummary(r.Context(), req.Ref, req.Turn, req.Result); err != nil {
		return err
	}
	g.publishLocalStoreChange(req.Ref, streamResults)
	writeJSON(w, http.StatusOK, struct{}{})
	return nil
}

// resultRef checks the same session visibility as transcript reads. The daemon
// resolves the source run itself, using only the gateway-authenticated ref.
func (g *Gateway) resultRef(r *http.Request) (store.Ref, error) {
	ref, err := g.parseRef(r)
	if err != nil {
		return ref, err
	}

	row, err := fleet.Get(r.Context(), g.store, ref)
	if err != nil || row.Owner != "" {
		return ref, statusError{http.StatusNotFound, turnresult.ErrNotFound}
	}
	return ref, nil
}

func (g *Gateway) turnResult(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.resultRef(r)
	if err != nil {
		return err
	}
	var q turnresult.Request
	if err = decode(r, &q); err != nil {
		return err
	}
	q.Key = ""
	q.TurnID = r.PathValue("turn")
	if !turnresult.ValidID(q.TurnID) || (q.AssetID != "" && !turnresult.ValidID(q.AssetID)) {
		return badRequest("invalid turn or result id")
	}
	st, err := g.results()
	if err != nil {
		return err
	}
	ctx := r.Context()
	if q.AssetID != "" && q.Review != (turnreview.Query{}) {
		return badRequest("asset and review queries must be separate")
	}
	if strings.HasPrefix(q.AssetID, "img_") {
		img, err := st.GetTurnImage(ctx, ref, q.AssetID)
		if err == nil && img.TurnID == q.TurnID && img.Asset.Status == "ready" {
			return writeResultContent(w, img, q.Thumbnail, true)
		}
	}
	var saved turnresult.Reply
	if q.AssetID == "" && q.Review == (turnreview.Query{}) {
		saved, err = st.GetTurnSummary(ctx, ref, q.TurnID)
		if err == nil {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, saved)
			return nil
		}
		if !errors.Is(err, turnresult.ErrNotFound) {
			return err
		}
	}
	result, err := g.queryTurnResult(ctx, ref, q)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (g *Gateway) turnAttachment(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.resultRef(r)
	if err != nil {
		return err
	}
	id := r.PathValue("asset")
	if !turnresult.ValidID(id) || !strings.HasPrefix(id, "img_") {
		return statusError{http.StatusNotFound, turnresult.ErrNotFound}
	}
	st, err := g.results()
	if err != nil {
		return err
	}
	thumb := boolParam(r.URL.Query().Get("thumbnail"))
	img, err := st.GetTurnImage(r.Context(), ref, id)
	if err == nil && img.Asset.Status == "ready" {
		return writeResultContent(w, img, thumb, false)
	}
	if err != nil && !errors.Is(err, turnresult.ErrNotFound) {
		return err
	}
	reply, err := g.queryTurnResult(r.Context(), ref, turnresult.Request{AssetID: id, Thumbnail: thumb})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, reply.Content)
	return nil
}

func (g *Gateway) queryTurnResult(ctx context.Context, ref store.Ref, q turnresult.Request) (turnresult.Reply, error) {
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	out, err := g.dispatch(ctx, ref.Machine, store.Command{Kind: "turn_result", Engine: ref.Engine, NativeID: ref.NativeID, TurnResult: &q})
	if err != nil {
		switch {
		case errors.Is(err, fleet.ErrOffline):
			return turnresult.Reply{}, statusError{http.StatusServiceUnavailable, err}
		case err.Error() == turnresult.ErrNotFound.Error(), err.Error() == turnreview.ErrFileNotFound.Error():
			return turnresult.Reply{}, statusError{http.StatusNotFound, err}
		case err.Error() == turnreview.ErrVersion.Error():
			return turnresult.Reply{}, statusError{http.StatusConflict, err}
		case err.Error() == turnresult.ErrInvalid.Error(), err.Error() == turnreview.ErrInvalid.Error():
			return turnresult.Reply{}, badRequest("%v", err)
		}
		return turnresult.Reply{}, statusError{http.StatusBadGateway, err}
	}
	var reply turnresult.Reply
	err = json.Unmarshal([]byte(out), &reply)
	return reply, err
}

func writeResultContent(w http.ResponseWriter, item store.TurnImage, thumbnail, wrapped bool) error {
	c := turnresult.Content{Name: item.Asset.Name, MIME: item.Asset.MIME, Data: item.Data}
	if thumbnail {
		c = turnresult.Thumbnail(c)
	}
	w.Header().Set("Cache-Control", "no-store")
	if wrapped {
		writeJSON(w, http.StatusOK, turnresult.Reply{Content: &c})
	} else {
		writeJSON(w, http.StatusOK, c)
	}
	return nil
}

func (g *Gateway) historyResults(ctx context.Context, ref store.Ref, events []engine.Event) []turnresult.Update {
	st, ok := g.store.(store.TurnResultStore)
	if !ok {
		return nil
	}
	turns := resultTurns(events, "")
	if len(turns) == 0 {
		return nil
	}
	row, err := g.store.GetSession(ctx, ref)
	if err != nil || row.Owner != "" {
		return nil
	}
	results, _ := st.ListTurnSummaries(ctx, ref, turns)
	return results
}

func resultTurns(events []engine.Event, target string) []string {
	var turns []string
	seen := map[string]bool{}
	if target != "" {
		turns = append(turns, target)
		seen[target] = true
	}
	for i := len(events) - 1; i >= 0; i-- {
		turn := events[i].TurnID
		if strings.HasPrefix(turn, "turn_") && !seen[turn] {
			seen[turn] = true
			turns = append(turns, turn)
		}
	}
	return turns
}

// Results share the existing detail watch. Refreshing a list never touches
// checkpoints or attachment rows, and a watch only reads its visible turns.
func (c *streamConn) refreshTurnResults(w *streamWatch) {
	st, ok := c.g.store.(store.TurnResultStore)
	if !ok || len(w.resultTurns) == 0 {
		return
	}
	row, err := c.g.store.GetSession(c.ctx, w.ref)
	if err != nil || row.Owner != "" {
		return
	}
	results, err := st.ListTurnSummaries(c.ctx, w.ref, w.resultTurns)
	if err != nil {
		return
	}
	sent := make(map[string]turnresult.Reply, len(results))
	var changes []turnresult.Update
	for _, item := range results {
		sent[item.TurnID] = item.Result
		if !reflect.DeepEqual(w.resultState[item.TurnID], item.Result) {
			changes = append(changes, item)
		}
	}
	w.resultState = sent
	for batch := range slices.Chunk(changes, 64) {
		if !c.current(w) {
			return
		}
		c.send(streamMessage{Type: streamproto.TypeTurnResults, Session: w.key, Results: batch})
	}
}
