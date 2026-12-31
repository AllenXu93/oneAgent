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
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnreview"
	"github.com/AllenXu93/oneAgent/store"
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
		!turnresult.ValidID(req.Asset.ID) || (req.TurnID != "" && !turnresult.ValidID(req.TurnID)) ||
		req.SourceGeneration < 0 || req.SummaryRevision < 0 {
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
		if writeStaleGeneration(w, err) || writeStaleSummaryRevision(w, err) {
			return nil
		}
		return err
	}
	w.Header().Set("X-OneAgent-Image-Repair", "1")
	w.Header().Set("X-OneAgent-Summary-Revision", "1")
	writeJSON(w, http.StatusOK, struct{}{})
	return nil
}

type resultSummaryUpload struct {
	Ref              store.Ref        `json:"ref"`
	Turn             string           `json:"turn_id"`
	Result           turnresult.Reply `json:"result"`
	SourceGeneration int64            `json:"source_generation,omitempty"`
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
		req.SourceGeneration < 0 || req.Result.Revision < 0 ||
		req.Result.Content != nil || len(req.Result.Review.Files) > 0 || req.Result.Review.Patch != nil ||
		len(req.Result.Images) > turnresult.MaxAssets || len(req.Result.Artifacts) > turnresult.MaxAssets {
		return badRequest("invalid turn result summary")
	}
	st, err := g.results()
	if err != nil {
		return err
	}
	if fs, ok := st.(store.FencedSummarySink); ok {
		err = fs.PutTurnSummaryAt(r.Context(), req.Ref, req.Turn, req.Result, req.SourceGeneration)
	} else {
		err = st.PutTurnSummary(r.Context(), req.Ref, req.Turn, req.Result)
	}
	if err != nil {
		if writeStaleGeneration(w, err) || writeStaleSummaryRevision(w, err) {
			return nil
		}
		return err
	}
	g.publishLocalStoreChange(req.Ref, streamResults)
	w.Header().Set("X-OneAgent-Summary-Revision", "1")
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
		byTurn, hasByTurn := st.(store.TurnImageForTurnStore)
		img, err := st.GetTurnImage(ctx, ref, q.AssetID)
		if err == nil && img.Asset.Status == "ready" {
			match, merr := cachedTurnImageMatchesExplicitTurn(ctx, st, ref, q.TurnID, img, hasByTurn)
			if merr != nil {
				return merr
			}
			if match {
				return writeResultContent(w, img, q.Thumbnail, true)
			}
		}
		if hasByTurn {
			tImg, terr := byTurn.GetTurnImageForTurn(ctx, ref, q.TurnID, q.AssetID)
			if terr == nil && tImg.Asset.Status == "ready" {
				return writeResultContent(w, tImg, q.Thumbnail, true)
			}
			if terr != nil && !errors.Is(terr, turnresult.ErrNotFound) {
				return terr
			}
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
		if strings.HasPrefix(q.AssetID, "img_") && errors.Is(err, fleet.ErrOffline) && turnSummaryRemovedImage(ctx, st, ref, q.TurnID, q.AssetID) {
			return statusError{http.StatusNotFound, turnresult.ErrNotFound}
		}
		return err
	}
	if strings.HasPrefix(q.AssetID, "img_") && result.Content != nil {
		verified, verr := verifyLiveTurnImage(ctx, st, ref, q.TurnID, q.AssetID, result.Content, q.Thumbnail, func() (*turnresult.Content, error) {
			fullReq := q
			fullReq.Thumbnail = false
			fullReply, ferr := g.queryTurnResult(ctx, ref, fullReq)
			if ferr != nil {
				return nil, ferr
			}
			return fullReply.Content, nil
		})
		if verr != nil {
			return verr
		}
		result.Content = verified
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
	turnID := r.URL.Query().Get("turn_id")
	if turnID != "" && !turnresult.ValidID(turnID) {
		return badRequest("invalid turn id")
	}
	byTurn, hasByTurn := st.(store.TurnImageForTurnStore)
	cachedTurnID := ""
	img, err := st.GetTurnImage(r.Context(), ref, id)
	if err == nil {
		cachedTurnID = img.TurnID
		if img.Asset.Status == "ready" {
			var match bool
			var merr error
			if turnID != "" {
				match, merr = cachedTurnImageMatchesExplicitTurn(r.Context(), st, ref, turnID, img, hasByTurn)
			} else {
				match, merr = cachedTurnImageMatchesSummary(r.Context(), st, ref, "", img, hasByTurn)
			}
			if merr != nil {
				return merr
			}
			if match {
				return writeResultContent(w, img, thumb, false)
			}
		}
	}
	if err != nil && !errors.Is(err, turnresult.ErrNotFound) {
		return err
	}
	if hasByTurn {
		tImg, terr := byTurn.GetTurnImageForTurn(r.Context(), ref, turnID, id)
		if terr == nil && tImg.Asset.Status == "ready" {
			return writeResultContent(w, tImg, thumb, false)
		}
		if terr != nil && !errors.Is(terr, turnresult.ErrNotFound) {
			return terr
		}
	}
	reply, err := g.queryTurnResult(r.Context(), ref, turnresult.Request{TurnID: turnID, AssetID: id, Thumbnail: thumb})
	if err != nil {
		if turnID != "" && errors.Is(err, fleet.ErrOffline) && turnSummaryRemovedImage(r.Context(), st, ref, turnID, id) {
			return statusError{http.StatusNotFound, turnresult.ErrNotFound}
		}
		return err
	}
	if reply.Content != nil {
		// On attachment downloads with explicit turn_id, verify against that
		// turn's summary; without turn_id, prefer the latest generation/revision
		// summary referencing id so a re-attributed attachment is never
		// validated against an obsolete turn's summary.
		verifyTurnID := turnID
		if verifyTurnID == "" {
			if _, hasLookup := st.(store.TurnSummaryAssetLookup); !hasLookup {
				verifyTurnID = cachedTurnID
			}
		}
		verified, verr := verifyLiveTurnImage(r.Context(), st, ref, verifyTurnID, id, reply.Content, thumb, func() (*turnresult.Content, error) {
			fullReply, ferr := g.queryTurnResult(r.Context(), ref, turnresult.Request{TurnID: turnID, AssetID: id, Thumbnail: false})
			if ferr != nil {
				return nil, ferr
			}
			return fullReply.Content, nil
		})
		if verr != nil {
			return verr
		}
		reply.Content = verified
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, reply.Content)
	return nil
}

func lookupSummaryAsset(ctx context.Context, st store.TurnResultStore, ref store.Ref, turnID, assetID string) (turnresult.Asset, bool, error) {
	if turnID != "" {
		summary, err := st.GetTurnSummary(ctx, ref, turnID)
		if errors.Is(err, turnresult.ErrNotFound) {
			return turnresult.Asset{}, false, nil
		}
		if err != nil {
			return turnresult.Asset{}, false, err
		}
		for _, item := range summary.Images {
			if item.ID == assetID {
				return item, true, nil
			}
		}
		return turnresult.Asset{}, false, nil
	}
	if lookup, ok := st.(store.TurnSummaryAssetLookup); ok {
		return lookup.LookupTurnSummaryAsset(ctx, ref, assetID)
	}
	return turnresult.Asset{}, false, nil
}

func verifyLiveTurnImage(ctx context.Context, st store.TurnResultStore, ref store.Ref, turnID, assetID string, content *turnresult.Content, thumbnail bool, fetchFull func() (*turnresult.Content, error)) (*turnresult.Content, error) {
	if content == nil {
		return nil, nil
	}
	expected, found, err := lookupSummaryAsset(ctx, st, ref, turnID, assetID)
	if err != nil {
		return nil, err
	}
	if !found || expected.Status != "ready" || expected.Version == "" {
		return content, nil
	}
	if content.Version != "" {
		if content.Version != expected.Version {
			return nil, statusError{http.StatusConflict, turnreview.ErrVersion}
		}
		if !thumbnail && len(content.Data) > 0 && len(expected.Version) == 64 && turnresult.Digest(content.Data) != expected.Version {
			return nil, statusError{http.StatusConflict, turnreview.ErrVersion}
		}
		return content, nil
	}
	if len(content.Data) > 0 && len(expected.Version) == 64 && turnresult.Digest(content.Data) == expected.Version {
		return content, nil
	}
	if !thumbnail {
		return nil, statusError{http.StatusConflict, turnreview.ErrVersion}
	}
	// Legacy daemon returned an unversioned thumbnail whose digest does not
	// match the full-size summary version (either resized fresh bytes or stale
	// bytes). Fetch the full image to verify its digest before thumbnailing.
	if fetchFull == nil {
		return nil, statusError{http.StatusConflict, turnreview.ErrVersion}
	}
	full, err := fetchFull()
	if err != nil {
		return nil, err
	}
	if full == nil || len(full.Data) == 0 {
		return nil, statusError{http.StatusConflict, turnreview.ErrVersion}
	}
	if full.Version != "" && full.Version != expected.Version {
		return nil, statusError{http.StatusConflict, turnreview.ErrVersion}
	}
	if len(expected.Version) == 64 && turnresult.Digest(full.Data) != expected.Version {
		return nil, statusError{http.StatusConflict, turnreview.ErrVersion}
	}
	thumbContent := turnresult.Thumbnail(*full)
	return &thumbContent, nil
}

func cachedImageMatchesAsset(img store.TurnImage, expected turnresult.Asset) bool {
	if expected.Status != "ready" {
		return false
	}
	if expected.Version != "" {
		if img.Asset.Version != "" && img.Asset.Version != expected.Version {
			return false
		}
		if len(img.Data) > 0 && len(expected.Version) == 64 && turnresult.Digest(img.Data) != expected.Version {
			return false
		}
	}
	return true
}

func turnSummaryRemovedImage(ctx context.Context, st store.TurnResultStore, ref store.Ref, turnID, id string) bool {
	if turnID == "" || id == "" {
		return false
	}
	if checker, ok := st.(store.TurnImageRemovalChecker); ok {
		removed, err := checker.IsTurnImageRemoved(ctx, ref, turnID, id)
		return err == nil && removed
	}
	return false
}

func cachedTurnImageMatchesExplicitTurn(ctx context.Context, st store.TurnResultStore, ref store.Ref, turnID string, img store.TurnImage, deferUnversioned bool) (bool, error) {
	summary, err := st.GetTurnSummary(ctx, ref, turnID)
	if errors.Is(err, turnresult.ErrNotFound) {
		return img.TurnID == turnID, nil
	}
	if err != nil {
		return false, err
	}
	for _, expected := range summary.Images {
		if expected.ID != img.Asset.ID {
			continue
		}
		if expected.Status == "ready" && expected.Version == "" && deferUnversioned {
			return false, nil
		}
		return cachedImageMatchesAsset(img, expected), nil
	}
	return img.TurnID == turnID && len(summary.Images) >= turnresult.MaxAssets, nil
}

func cachedTurnImageMatchesSummary(ctx context.Context, st store.TurnResultStore, ref store.Ref, explicitTurnID string, img store.TurnImage, deferUnversioned bool) (bool, error) {
	turnID := explicitTurnID
	if turnID == "" {
		if _, hasLookup := st.(store.TurnSummaryAssetLookup); !hasLookup {
			turnID = img.TurnID
		}
	}
	expected, found, err := lookupSummaryAsset(ctx, st, ref, turnID, img.Asset.ID)
	if err != nil {
		return false, err
	}
	if !found {
		return true, nil
	}
	if expected.Status == "ready" && expected.Version == "" && deferUnversioned {
		return false, nil
	}
	return cachedImageMatchesAsset(img, expected), nil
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
	version := item.Asset.Version
	if version == "" && len(item.Data) > 0 {
		version = turnresult.Digest(item.Data)
	}
	c := turnresult.Content{Name: item.Asset.Name, MIME: item.Asset.MIME, Version: version, Data: item.Data}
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
