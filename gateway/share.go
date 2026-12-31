//go:build darwin || linux

package gateway

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"mime"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

const shareFileLimit = 16 << 20

func (g *Gateway) registerShares() {
	g.mux.Handle("GET /v1/sessions/{ref}/shares", g.guard(true, g.listShares))
	g.mux.Handle("POST /v1/sessions/{ref}/turns/{turn}/share", g.guard(true, g.createShare))
	g.mux.Handle("DELETE /v1/sessions/{ref}/shares/{id}", g.guard(true, g.revokeShare))
	g.mux.HandleFunc("GET /share/{token}", g.guestShare)
	g.mux.HandleFunc("GET /share/{token}/files/{id}", g.guestFile)
}

func (g *Gateway) shares() (store.ShareStore, error) {
	db, ok := g.store.(store.ShareStore)
	if !ok {
		return nil, statusError{http.StatusNotImplemented, errors.New("sharing is unavailable")}
	}
	return db, nil
}

func (g *Gateway) createShare(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.resultRef(r)
	if err != nil {
		return err
	}
	db, err := g.shares()
	if err != nil {
		return err
	}
	var req struct {
		Title       string   `json:"title"`
		IncludeUser bool     `json:"include_user"`
		Files       []string `json:"files"`
		Hours       int      `json:"hours"`
		Preview     bool     `json:"preview"`
		Proof       string   `json:"proof"`
	}
	if err = decodeLimit(r, &req, 8<<10); err != nil {
		return err
	}
	turn := r.PathValue("turn")
	req.Title = strings.TrimSpace(req.Title)
	if !turnresult.ValidID(turn) || len(req.Title) > 120 || len(req.Files) > 8 || req.Hours < 1 || req.Hours > 168 {
		return badRequest("invalid title, turn, files, or expiry (1–168 hours)")
	}
	if req.Title == "" {
		req.Title = "会话结果"
	}
	ctx := r.Context()
	messages, err := db.ShareMessages(ctx, ref, turn, req.IncludeUser)
	if errors.Is(err, store.ErrShareTooLarge) {
		return statusError{http.StatusRequestEntityTooLarge, err}
	}
	if err != nil {
		return err
	}
	share := store.Share{Title: req.Title, Messages: messages, ExpiresAt: time.Now().Add(time.Duration(req.Hours) * time.Hour)}
	if len(req.Files) > 0 {
		share.Files, err = g.shareFiles(ctx, ref, turn, req.Files, req.Preview)
		if err != nil {
			return err
		}
	}
	if len(share.Messages) == 0 && len(share.Files) == 0 {
		return notFound(store.ErrShareNotFound)
	}
	copy := share
	copy.ExpiresAt = time.Time{}
	data, err := json.Marshal(struct {
		store.Share
		Hours int
	}{copy, req.Hours})
	if err != nil {
		return err
	}
	proof := turnresult.Digest(data)
	w.Header().Set("Cache-Control", "no-store")
	if req.Preview {
		writeJSON(w, http.StatusOK, struct {
			store.Share
			Proof string `json:"proof"`
		}{share, proof})
		return nil
	}
	if proof != req.Proof {
		return statusError{http.StatusConflict, errors.New("share contents changed; preview the snapshot again")}
	}
	var id [16]byte
	var secret [32]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	if _, err := rand.Read(secret[:]); err != nil {
		return err
	}
	token := base64.RawURLEncoding.EncodeToString(secret[:])
	share.ID = "share_" + hex.EncodeToString(id[:])
	if err := db.CreateShare(ctx, imageOwner(r), ref.Machine, ref.String(), turnresult.Digest(secret[:]), share); err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, struct {
		store.Share
		Path string `json:"path"`
	}{share, "/share/" + token})
	return nil
}

func (g *Gateway) shareFiles(ctx context.Context, ref store.Ref, turn string, ids []string, preview bool) ([]store.ShareFile, error) {
	db, err := g.results()
	if err != nil {
		return nil, err
	}
	summary, err := db.GetTurnSummary(ctx, ref, turn)
	if errors.Is(err, turnresult.ErrNotFound) {
		return nil, notFound(err)
	}
	if err != nil {
		return nil, err
	}
	available := append(slices.Clone(summary.Images), summary.Artifacts...)
	seen := map[string]bool{}
	files := make([]store.ShareFile, 0, len(ids))
	var total int64
	for _, id := range ids {
		idx := slices.IndexFunc(available, func(asset turnresult.Asset) bool { return asset.ID == id && asset.Status == "ready" })
		if !turnresult.ValidID(id) || seen[id] || idx < 0 {
			return nil, badRequest("select unique, available files from this turn")
		}
		seen[id] = true
		asset := available[idx]
		file := store.ShareFile{ID: id, Name: path.Base(strings.ReplaceAll(asset.Name, "\\", "/"))}
		size := asset.Size
		if !preview {
			if strings.HasPrefix(id, "img_") {
				item, err := db.GetTurnImage(ctx, ref, id)
				if err != nil || item.TurnID != turn || item.Asset.Status != "ready" {
					return nil, notFound(turnresult.ErrNotFound)
				}
				file.Data = turnresult.Content{MIME: item.Asset.MIME, Data: item.Data}
			} else {
				result, err := g.queryTurnResult(ctx, ref, turnresult.Request{TurnID: turn, AssetID: id})
				if err != nil {
					return nil, err
				}
				if result.Content == nil {
					return nil, notFound(turnresult.ErrNotFound)
				}
				file.Data = *result.Content
			}
			size = int64(len(file.Data.Data))
		}
		total += size
		if total > shareFileLimit {
			return nil, statusError{http.StatusRequestEntityTooLarge, store.ErrShareTooLarge}
		}
		files = append(files, file)
	}
	return files, nil
}

func (g *Gateway) listShares(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.resultRef(r)
	if err != nil {
		return err
	}
	db, err := g.shares()
	if err != nil {
		return err
	}
	shares, err := db.ListShares(r.Context(), imageOwner(r), ref.String(), time.Now())
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, shares)
	return nil
}

func (g *Gateway) revokeShare(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseRef(r)
	if err != nil {
		return err
	}
	db, err := g.shares()
	if err != nil {
		return err
	}
	err = db.RevokeShare(r.Context(), imageOwner(r), ref.String(), r.PathValue("id"))
	if errors.Is(err, store.ErrShareNotFound) {
		return notFound(err)
	}
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

func guestDigest(token string) string {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(decoded) != 32 {
		return ""
	}
	return turnresult.Digest(decoded)
}

func guestHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; sandbox allow-downloads")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
}

var guestTemplate = template.Must(template.New("share").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Share.Title}} · oneAgent</title><style>
body{font:16px/1.55 system-ui;max-width:48rem;margin:2rem auto;padding:0 1rem;color:#172032;background:#f3f5f8}
header{margin-bottom:1.5rem}small{color:#48566b}article,section{padding:.8rem 1rem;margin-bottom:.75rem;background:white;border:1px solid #d7dee9;border-radius:.8rem}
article p{margin:.35rem 0;white-space:pre-wrap;overflow-wrap:anywhere}a{color:#144b9c}li{margin:.45rem 0}
</style></head><body><header><small>oneAgent · 只读分享</small><h1>{{.Share.Title}}</h1></header>
{{range .Share.Messages}}<article><strong>{{if eq .Role "user"}}用户{{else}}助手{{end}}</strong><p>{{.Text}}</p></article>{{end}}
{{if .Share.Files}}<section><strong>文件</strong><ul>{{range .Share.Files}}<li><a href="/share/{{$.Token}}/files/{{.ID}}">{{.Name}}</a></li>{{end}}</ul></section>{{end}}
</body></html>`))

func (g *Gateway) guestShare(w http.ResponseWriter, r *http.Request) {
	guestHeaders(w)
	db, err := g.shares()
	token := r.PathValue("token")
	digest := guestDigest(token)
	if err != nil || digest == "" {
		http.NotFound(w, r)
		return
	}
	share, err := db.OpenShare(r.Context(), digest, g.scheduleMachines(), time.Now())
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = guestTemplate.Execute(w, struct {
		Share store.Share
		Token string
	}{share, token})
}

func (g *Gateway) guestFile(w http.ResponseWriter, r *http.Request) {
	guestHeaders(w)
	db, err := g.shares()
	digest := guestDigest(r.PathValue("token"))
	id := r.PathValue("id")
	if err != nil || digest == "" || !turnresult.ValidID(id) {
		http.NotFound(w, r)
		return
	}
	data, err := db.OpenShareFile(r.Context(), digest, id, g.scheduleMachines(), time.Now())
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": data.Name}))
	_, _ = w.Write(data.Data)
}
