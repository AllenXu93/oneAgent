//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/gatewayclient"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/AllenXu93/oneAgent/turnresult"
	"github.com/AllenXu93/oneAgent/turnreview"
)

var cachedImageName = regexp.MustCompile(`^[a-f0-9]{64}\.(png|jpg|gif|webp|bmp)$`)

func resultImageSource(cwd, source string) ([]byte, error) {
	u, err := url.Parse(source)
	if err != nil || source == "" || (u.Scheme != "" && (u.Scheme != "file" || u.Host != "")) || u.Host != "" {
		return nil, turnresult.ErrNotFound
	}
	path := u.Path
	if cache, err := engine.CachedImageDir(); err == nil {
		if filepath.Dir(path) == cache && cachedImageName.MatchString(filepath.Base(path)) {
			data, err := readResultFile(cache, filepath.Base(path), turnresult.MaxImage)
			if err == nil && turnresult.Digest(data) == strings.SplitN(filepath.Base(path), ".", 2)[0] {
				return data, nil
			}
			return nil, turnresult.ErrNotFound
		}
	}
	if cwd == "" {
		return nil, turnresult.ErrNotFound
	}
	if filepath.IsAbs(path) {
		path, err = filepath.Rel(cwd, path)
		if err != nil {
			return nil, err
		}
	}
	if !filepath.IsLocal(path) {
		return nil, turnresult.ErrNotFound
	}
	return readResultFile(cwd, path, turnresult.MaxImage)
}

// Agy writes uploaded images and rendered tool results outside the working
// directory. The collected transcript identifies this particular conversation;
// a path mentioned in a message cannot select another conversation's files.
func agyResultImage(ctx context.Context, db *local.Store, ref store.Ref, source string) ([]byte, error) {
	u, err := url.Parse(source)
	if err != nil || u.Host != "" || u.Scheme != "" && u.Scheme != "file" || !filepath.IsAbs(u.Path) {
		return nil, turnresult.ErrNotFound
	}
	p, ok, err := db.ProgressOf(ctx, local.Key{Engine: ref.Engine, NativeID: ref.NativeID})
	if err != nil || !ok || p.Excluded {
		return nil, turnresult.ErrNotFound
	}
	logDir := filepath.Dir(p.Path)
	brain := filepath.Dir(filepath.Dir(logDir))
	base := filepath.Base(p.Path)
	if (base != "transcript_full.jsonl" && base != "transcript.jsonl") || filepath.Base(brain) != ref.NativeID ||
		logDir != filepath.Join(brain, ".system_generated", "logs") {
		return nil, turnresult.ErrNotFound
	}
	rel, err := filepath.Rel(brain, u.Path)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, turnresult.ErrNotFound
	}
	subdir := filepath.Dir(rel)
	if subdir != ".user_uploaded" && subdir != filepath.Join(".system_generated", "logs", "media") {
		return nil, turnresult.ErrNotFound
	}
	dir, err := os.OpenRoot(brain)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	for _, component := range strings.Split(subdir, string(filepath.Separator)) {
		expected, err := dir.Lstat(component)
		if err != nil || !expected.IsDir() {
			return nil, turnresult.ErrNotFound
		}
		child, err := dir.OpenRoot(component)
		if err != nil {
			return nil, err
		}
		defer child.Close()
		actual, err := child.Stat(".")
		if err != nil || !os.SameFile(expected, actual) {
			return nil, turnresult.ErrNotFound
		}
		dir = child
	}
	return readResultInRoot(dir, filepath.Base(rel), turnresult.MaxImage)
}

func readResultFile(root, path string, limit int64) ([]byte, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return readResultInRoot(dir, path, limit)
}

func readResultInRoot(dir *os.Root, path string, limit int64) ([]byte, error) {
	info, err := dir.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, turnresult.ErrInvalid
	}
	file, err := dir.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, turnresult.ErrInvalid
	}
	return turnresult.ReadBounded(file, limit)
}

func imageOccurrence(identity string, index int) string {
	return "img_" + turnresult.Digest(fmt.Appendf(nil, "%s\x00%d", identity, index))
}

func nativeImageIdentity(offset int64, index int, e engine.Event) string {
	return fmt.Sprintf("n/%d/%d/%d/%s/%s", offset, index, e.Time.UnixNano(), e.NativeMessageID, turnresult.Digest([]byte(messageMatchText(e.MediaText()))))
}

func conversationImage(ctx context.Context, db *local.Store, ref store.Ref, cwd, source string) ([]byte, error) {
	data, err := resultImageSource(cwd, source)
	if err != nil && ref.Engine == "agy" && ref.NativeID != "" {
		return agyResultImage(ctx, db, ref, source)
	}
	return data, err
}

func agyMatchingImages(ctx context.Context, db *local.Store, ref store.Ref, cwd, workerText, nativeText string) bool {
	_, worker := engine.MessageParts(workerText)
	_, native := engine.MessageParts(nativeText)
	if len(worker) == 0 || len(worker) != len(native) {
		return false
	}
	for i, a := range worker {
		b := native[i]
		if a.Source == "" || b.Source == "" {
			return false
		}
		if a.Source == b.Source {
			continue
		}
		w, err := conversationImage(ctx, db, ref, cwd, a.Source)
		if err != nil {
			return false
		}
		n, err := conversationImage(ctx, db, ref, cwd, b.Source)
		if err != nil || !bytes.Equal(w, n) {
			return false
		}
	}
	return true
}

func materializeImages(ctx context.Context, db *local.Store, ref store.Ref, key, cwd, identity string, e *engine.Event) ([]turnresult.Asset, error) {
	parts, images := engine.MessageParts(e.MediaText())
	if len(parts) == 0 {
		return nil, nil
	}
	assets := make([]turnresult.Asset, 0, len(images))
	for i, image := range images {
		id := imageOccurrence(identity, i)
		part := &parts[image.Part]
		part.AttachmentID = id
		_, asset, _, err := db.ResultAsset(ctx, key, id, false)
		if err != nil && !errors.Is(err, turnresult.ErrNotFound) {
			return nil, err
		}
		if asset.Status == "ready" {
			part.Status = asset.Status
			assets = append(assets, asset)
			continue
		}
		if asset.ID == "" {
			asset = turnresult.Asset{ID: id, Name: fmt.Sprintf("图片 %d", i+1), Status: "missing"}
		}
		var data []byte
		if image.Source != "" {
			b, readErr := conversationImage(ctx, db, ref, cwd, image.Source)
			if readErr == nil {
				if mime, mimeErr := turnresult.ImageType(b); mimeErr == nil {
					asset.MIME, asset.Version, asset.Size, asset.Status = mime, turnresult.Digest(b), int64(len(b)), "ready"
					data = b
				}
			}
		}
		if err = db.PutResultAsset(ctx, key, e.TurnID, false, asset, data); err != nil {
			return nil, err
		}
		part.Status = asset.Status
		assets = append(assets, asset)
	}
	e.Parts = parts
	return assets, nil
}

type resultQueries struct {
	manager       *session.Manager
	db            *local.Store
	conversations *Conversations
}

func (q resultQueries) resolve(ctx context.Context, key string) (session.Conversation, error) {
	c, err := q.manager.Conversation(ctx, key)
	if err != nil {
		return c, err
	}
	if len(c.Managed) == 0 {
		if _, err = q.db.GetSession(ctx, c.Ref); err != nil {
			return c, turnresult.ErrNotFound
		}
	}
	return c, nil
}

func (q resultQueries) summary(ctx context.Context, c session.Conversation, turn string, review turnreview.Query) (turnresult.Reply, error) {
	out := turnresult.Reply{}
	out.Review = turnreview.WithoutBaseline()
	// A resumed conversation may retain several worker runs. Never trust a
	// client-provided managed ID for a remote session.
	for i := len(c.Managed) - 1; i >= 0; i-- {
		got, err := q.manager.Review(ctx, c.Managed[i].ID, turn, turnreview.Query{})
		if err != nil {
			return out, err
		}
		if got.Summary == turnreview.WithoutBaseline().Summary {
			continue
		}
		out.Review = got
		if review != (turnreview.Query{}) {
			out.Review, err = q.manager.Review(ctx, c.Managed[i].ID, turn, review)
			if err != nil {
				return out, err
			}
		}
		break
	}
	if review != (turnreview.Query{}) && out.Review.Summary.Reason == "no_baseline" {
		return out, turnreview.ErrVersion
	}
	var err error
	out.Images, err = q.db.ResultTurnImages(ctx, c.ID, turn)
	if err != nil {
		return out, err
	}
	out.Artifacts, err = q.db.ResultArtifacts(ctx, c.ID, turn)
	return out, err
}

func (q resultQueries) read(ctx context.Context, req turnresult.Request) (turnresult.Reply, error) {
	if (req.TurnID != "" && !turnresult.ValidID(req.TurnID)) || (req.AssetID != "" && !turnresult.ValidID(req.AssetID)) ||
		(req.AssetID == "" && req.TurnID == "") || (req.AssetID != "" && req.Review != (turnreview.Query{})) {
		return turnresult.Reply{}, turnresult.ErrInvalid
	}
	c, err := q.resolve(ctx, req.Key)
	if err != nil {
		return turnresult.Reply{}, err
	}
	if req.AssetID != "" {
		// An attachment already published in this conversation can be
		// served while another transcript holds the reconciliation lock.
		out, err := q.readAsset(ctx, c, req)
		if !errors.Is(err, turnresult.ErrNotFound) {
			return out, err
		}
	}
	_, _, err = q.conversations.snapshot(ctx, c.ID, true)
	if err != nil {
		return turnresult.Reply{}, err
	}
	if req.AssetID != "" {
		return q.readAsset(ctx, c, req)
	}
	return q.summary(ctx, c, req.TurnID, req.Review)
}

func (q resultQueries) readAsset(ctx context.Context, c session.Conversation, req turnresult.Request) (turnresult.Reply, error) {
	turn, asset, data, err := q.db.ResultAsset(ctx, c.ID, req.AssetID, true)
	if errors.Is(err, turnresult.ErrNotFound) && c.Ref.NativeID != "" {
		// The upload view of a native event uses an ID based on its original
		// file position even when the managed journal has another observation.
		turn, asset, data, err = q.db.ResultAsset(ctx, c.Ref.Engine+":"+c.Ref.NativeID, req.AssetID, true)
	}
	if err != nil {
		return turnresult.Reply{}, err
	}
	if asset.Status != "ready" || (req.TurnID != "" && turn != req.TurnID) ||
		(req.TurnID == "" && strings.HasPrefix(req.AssetID, "file_")) {
		return turnresult.Reply{}, turnresult.ErrNotFound
	}
	content := turnresult.Content{Name: asset.Name, MIME: asset.MIME, Data: data}
	if req.Thumbnail {
		content = turnresult.Thumbnail(content)
	}
	return turnresult.Reply{Content: &content}, nil
}

func (q resultQueries) publish(ctx context.Context, req turnresult.PublishRequest) (turnresult.Asset, error) {
	if !turnresult.ValidID(req.TurnID) || !filepath.IsAbs(req.Path) {
		return turnresult.Asset{}, turnresult.ErrInvalid
	}
	c, err := q.resolve(ctx, req.Key)
	if err != nil {
		return turnresult.Asset{}, err
	}
	if _, _, err = q.conversations.snapshot(ctx, c.ID, true); err != nil {
		return turnresult.Asset{}, err
	}
	if ok, err := q.db.HasResultTurn(ctx, c.ID, req.TurnID); err != nil || !ok {
		if err == nil {
			err = turnresult.ErrNotFound
		}
		return turnresult.Asset{}, err
	}
	items, err := q.db.ResultArtifacts(ctx, c.ID, req.TurnID)
	if err != nil {
		return turnresult.Asset{}, err
	}
	if len(items) >= turnresult.MaxAssets {
		return turnresult.Asset{}, turnresult.ErrInvalid
	}
	data, err := readResultFile(filepath.Dir(req.Path), filepath.Base(req.Path), turnresult.MaxArtifact)
	if err != nil {
		return turnresult.Asset{}, err
	}
	name := filepath.Base(req.Path)
	mime := http.DetectContentType(data)
	if m, e := turnresult.ImageType(data); e == nil {
		mime = m
	} else if utf8.Valid(data) && !strings.ContainsRune(string(data), 0) {
		if strings.HasPrefix(mime, "text/html") || strings.EqualFold(filepath.Ext(name), ".html") {
			mime = "text/html"
		} else {
			mime = "text/plain"
		}
	} else {
		mime = "application/octet-stream"
	}
	a := turnresult.Asset{ID: "file_" + rand.Text(), Name: name, MIME: mime, Version: turnresult.Digest(data), Status: "ready", Size: int64(len(data))}
	err = q.db.PutResultAsset(ctx, c.ID, req.TurnID, true, a, data)
	if err == nil {
		err = q.db.QueueResultSummary(ctx, c.ID, req.TurnID)
	}
	return a, err
}

func (q resultQueries) revoke(ctx context.Context, key, turn, id string) error {
	c, err := q.resolve(ctx, key)
	if err != nil {
		return err
	}
	if err = q.db.RevokeResultArtifact(ctx, c.ID, turn, id); err != nil {
		return err
	}
	return q.db.QueueResultSummary(ctx, c.ID, turn)
}

func (f *Fleet) resultQueries() resultQueries {
	return resultQueries{f.manager, f.db, f.conversations}
}

type resultBackend interface {
	TurnResult(ctx context.Context, ref store.Ref, req turnresult.Request) (turnresult.Reply, error)
	TurnAttachment(ctx context.Context, ref store.Ref, id string, thumbnail bool) (turnresult.Content, error)
	UploadImage(ctx context.Context, req turnresult.Upload) (string, error)
}

func (f *Fleet) turnResult(ctx context.Context, req turnresult.Request) (turnresult.Reply, error) {
	r, ok := f.readRoute(ctx, req.Key)
	if ok && r.kind == fleetRemote {
		return f.remoteTurnResult(ctx, r, req)
	}
	if strings.HasPrefix(req.Key, "r:") {
		return turnresult.Reply{}, turnresult.ErrNotFound
	}
	return f.resultQueries().read(ctx, req)
}

func (f *Fleet) serveTurnResults(mux *http.ServeMux) {
	mux.HandleFunc("POST /fleet/turn-result", func(w http.ResponseWriter, r *http.Request) {
		var req turnresult.Request
		if decodeRequest(w, r, &req) {
			out, err := f.turnResult(r.Context(), req)
			writeFleet(w, out, err)
		}
	})
	mux.HandleFunc("POST /fleet/result-publish", func(w http.ResponseWriter, r *http.Request) {
		var req turnresult.PublishRequest
		if decodeRequest(w, r, &req) {
			out, err := f.resultQueries().publish(r.Context(), req)
			writeFleet(w, out, err)
		}
	})
	mux.HandleFunc("POST /fleet/result-revoke", func(w http.ResponseWriter, r *http.Request) {
		var req turnresult.Request
		if decodeRequest(w, r, &req) {
			err := f.resultQueries().revoke(r.Context(), req.Key, req.TurnID, req.AssetID)
			writeFleet(w, struct{}{}, err)
		}
	})
}

func (d *daemon) commandResult(ctx context.Context, c store.Command) (turnresult.Reply, error) {
	if c.TurnResult == nil || c.Engine == "" || c.NativeID == "" {
		return turnresult.Reply{}, turnresult.ErrInvalid
	}
	req := *c.TurnResult
	ref := store.Ref{Machine: d.cfg.Machine, Engine: c.Engine, NativeID: c.NativeID}
	req.Key = c.Engine + ":" + c.NativeID
	if id, ok := ref.ManagedCompletionID(); ok {
		req.Key = id
	}
	s := d.resultConversations()
	q := resultQueries{d.sessions, d.db, s}
	found, err := q.resolve(ctx, req.Key)
	if err != nil {
		return turnresult.Reply{}, turnresult.ErrNotFound
	}
	if len(found.Managed) > 0 {
		latest := found.Managed[len(found.Managed)-1]
		if d.cfg.Excluded(latest.CWD) || latest.Engine != c.Engine {
			return turnresult.Reply{}, turnresult.ErrNotFound
		}
	}
	if found.Ref.NativeID != "" {
		row, err := d.db.GetSession(ctx, found.Ref)
		if err != nil || row.Owner != "" || d.cfg.Excluded(row.CWD) {
			return turnresult.Reply{}, turnresult.ErrNotFound
		}
	}
	return q.read(ctx, req)
}

func (d *daemon) resultConversations() *Conversations {
	if d.conversations != nil {
		return d.conversations
	}
	return newConversations(d.sessions, d.db)
}

// Only a detail watch asks for summaries of the turns in its transcript window.
func (s *Conversations) sendLocalResultUpdates(ctx context.Context, c session.Conversation, turns []string, previous map[string]turnresult.Reply, send func(ConversationUpdate) error) error {
	q := resultQueries{s.manager, s.db, s}
	seen := make(map[string]bool, len(turns))
	var updates []turnresult.Update
	for _, turn := range turns {
		if !strings.HasPrefix(turn, "turn_") || seen[turn] {
			continue
		}
		seen[turn] = true
		result, err := q.summary(ctx, c, turn, turnreview.Query{})
		if err != nil || reflect.DeepEqual(previous[turn], result) {
			continue
		}
		previous[turn] = result
		updates = append(updates, turnresult.Update{TurnID: turn, Result: result})
		if len(updates) == 64 {
			if err := send(ConversationUpdate{Results: updates}); err != nil {
				return err
			}
			updates = nil
		}
	}
	if len(updates) > 0 {
		return send(ConversationUpdate{Results: updates})
	}
	return nil
}

func (f *Fleet) remoteTurnResult(ctx context.Context, r fleetRoute, req turnresult.Request) (turnresult.Reply, error) {
	f.remoteCfgMu.RLock()
	client, ok := f.remote.(resultBackend)
	gen := f.remoteGen
	f.remoteCfgMu.RUnlock()
	if !ok {
		return turnresult.Reply{}, f.remoteUnavailable("读取会话结果")
	}
	ref := store.Ref{Machine: r.machine, Engine: r.engine, NativeID: r.native}
	query, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	var reply turnresult.Reply
	var err error
	if req.TurnID == "" {
		var content turnresult.Content
		content, err = client.TurnAttachment(query, ref, req.AssetID, req.Thumbnail)
		if err == nil {
			reply.Content = &content
		}
	} else {
		reply, err = client.TurnResult(query, ref, req)
	}
	if f.remoteGeneration() != gen {
		return turnresult.Reply{}, f.remoteUnavailable("远程配置已更改")
	}
	cacheable := req.AssetID == "" || strings.HasPrefix(req.AssetID, "img_")
	cacheKind := "turn-results"
	cacheLimit := 48
	if req.AssetID != "" {
		cacheKind, cacheLimit = "turn-images", 16
	}
	cacheKey := resultCachePrefix(ref.String()) + req.TurnID + "\x00" + req.AssetID + "\x00" + fmt.Sprint(req.Thumbnail) + "\x00" +
		req.Review.Version + "\x00" + req.Review.FileID + "\x00" + fmt.Sprint(req.Review.List, ":", req.Review.Offset, ":", req.Review.Limit)
	if err == nil {
		f.authorizeRemoteCache(gen)
		if cacheable && (reply.Content == nil || len(reply.Content.Data) <= turnresult.MaxImage) {
			f.saveRemoteCache(query, gen, cacheKind, cacheKey, reply, cacheLimit)
		}
		return reply, nil
	}
	if f.rejectRemoteCache(ctx, gen, err) {
		return turnresult.Reply{}, err
	}
	for _, status := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict} {
		if gatewayclient.IsStatus(err, status) {
			if status == http.StatusNotFound && req.AssetID == "" && req.Review == (turnreview.Query{}) {
				f.forgetResultCache(ctx, gen, ref.String())
			} else {
				f.forgetRemoteCache(ctx, gen, cacheKind, cacheKey)
			}
			return turnresult.Reply{}, err
		}
	}
	if cacheable && ctx.Err() == nil && f.loadRemoteCache(ctx, cacheKind, cacheKey, &reply) && f.remoteGeneration() == gen {
		return reply, nil
	}
	return turnresult.Reply{}, err
}

func resultCachePrefix(ref string) string {
	return fmt.Sprintf("%d:%s:", len(ref), ref)
}

func (f *Fleet) forgetResultCache(ctx context.Context, gen int, ref string) {
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	if scope := f.remoteCacheScope(); scope != "" && f.db != nil && f.remoteGen == gen {
		_ = f.db.DeleteClientCache(ctx, scope, cacheResultWindow, "r:"+ref)
		for _, kind := range []string{"turn-images", "turn-results"} {
			_ = f.db.DeleteClientCachePrefix(ctx, scope, kind, resultCachePrefix(ref))
		}
	}
}
