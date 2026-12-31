package local

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

var legacyMessageImages = regexp.MustCompile(`!\[[^]\n]*\]\((?:<[^>\n]+>|[^)\n]+)\)`)

func legacyMessageMatchText(text string) string {
	if before, _, ok := strings.Cut(text, "\n\nLocal image files, to read with the Read tool:"); ok {
		text = before
	}
	return strings.TrimSpace(legacyMessageImages.ReplaceAllString(text, ""))
}

// ImageOccurrence computes the deterministic attachment ID for the index-th
// image in one event identity.
func ImageOccurrence(identity string, index int) string {
	return "img_" + turnresult.Digest(fmt.Appendf(nil, "%s\x00%d", identity, index))
}

// NativeImageIdentity computes the stable identity key for one native event.
func NativeImageIdentity(offset int64, index int, e engine.Event) string {
	return fmt.Sprintf("n/%d/%d/%d/%s/%s", offset, index, e.Time.UnixNano(), e.NativeMessageID, turnresult.Digest([]byte(legacyMessageMatchText(e.MediaText()))))
}

// NativeSourceKey computes the exact event alias stored in conversation_sources
// for one collected native event.
func NativeSourceKey(offset int64, index int, e engine.Event) (string, error) {
	e.Type = engine.NormalizeType(e.Type)
	e.MessageID, e.ClientMessageID = "", "" // Preserve the source aliases issued by older journals.
	payload, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("n/%d/%d/%x", offset, index, sha256.Sum256(payload)), nil
}

func normalizedMatchText(text string) string {
	parts, _ := engine.MessageParts(text)
	if len(parts) == 0 {
		return strings.Join(strings.Fields(text), " ")
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// MatchMessageImages maps each image index i in srcImgs to a matching image
// index j in dstImgs with the same non-empty Source URL. Same-URL occurrences
// prefer exact matching alt text before falling back to monotonic order (when
// counts are equal) or exact same-index pairing (when counts differ).
func MatchMessageImages(srcImgs, dstImgs []engine.MessageImage) []int {
	out := make([]int, len(srcImgs))
	for i := range out {
		out[i] = -1
	}
	srcByURL := map[string][]int{}
	for i, img := range srcImgs {
		if img.Source != "" {
			srcByURL[img.Source] = append(srcByURL[img.Source], i)
		}
	}
	dstByURL := map[string][]int{}
	for j, img := range dstImgs {
		if img.Source != "" {
			dstByURL[img.Source] = append(dstByURL[img.Source], j)
		}
	}
	for url, sIdxs := range srcByURL {
		dIdxs := dstByURL[url]
		if len(dIdxs) == 0 {
			continue
		}
		usedSrc := make([]bool, len(sIdxs))
		usedDst := make([]bool, len(dIdxs))
		// First pair occurrences whose non-empty alt text matches.
		srcByAlt := map[string][]int{}
		dstByAlt := map[string][]int{}
		var altOrder []string
		for k, si := range sIdxs {
			alt := srcImgs[si].Alt
			if alt == "" {
				continue
			}
			if _, seen := srcByAlt[alt]; !seen {
				altOrder = append(altOrder, alt)
			}
			srcByAlt[alt] = append(srcByAlt[alt], k)
		}
		for m, dj := range dIdxs {
			alt := dstImgs[dj].Alt
			if alt == "" {
				continue
			}
			dstByAlt[alt] = append(dstByAlt[alt], m)
		}
		for _, alt := range altOrder {
			sks := srcByAlt[alt]
			dms := dstByAlt[alt]
			if len(dms) == 0 {
				continue
			}
			if len(sks) == len(dms) {
				for idx := range sks {
					out[sIdxs[sks[idx]]] = dIdxs[dms[idx]]
					usedSrc[sks[idx]] = true
					usedDst[dms[idx]] = true
				}
				continue
			}
			for _, k := range sks {
				for _, m := range dms {
					if !usedDst[m] && dIdxs[m] == sIdxs[k] {
						out[sIdxs[k]] = dIdxs[m]
						usedSrc[k] = true
						usedDst[m] = true
						break
					}
				}
			}
			for _, k := range sks {
				if usedSrc[k] {
					continue
				}
				for _, m := range dms {
					if !usedDst[m] {
						out[sIdxs[k]] = dIdxs[m]
						usedSrc[k] = true
						usedDst[m] = true
						break
					}
				}
			}
		}
		var remSrc, remDst []int
		for k, si := range sIdxs {
			if !usedSrc[k] {
				remSrc = append(remSrc, si)
			}
		}
		for m, dj := range dIdxs {
			if !usedDst[m] {
				remDst = append(remDst, dj)
			}
		}
		if len(remSrc) == 0 || len(remDst) == 0 {
			continue
		}
		if len(remSrc) == len(remDst) {
			for k, si := range remSrc {
				out[si] = remDst[k]
			}
			continue
		}
		for _, si := range remSrc {
			for _, dj := range remDst {
				if dj == si {
					out[si] = dj
					break
				}
			}
		}
	}
	return out
}

// EventImageContentBase computes the offset- and image-position-independent
// base identity for an image referenced by an event, binding normalized type,
// timestamp, NativeMessageID, CallID, Tool, StreamID, TurnID, IsError,
// whitespace-normalized non-image message text (so deleting, rewriting, or
// reordering sibling images never invalidates unchanged images), and this
// image's own source URL.
func EventImageContentBase(e engine.Event, sourceURL string) string {
	typ := engine.NormalizeType(e.Type)
	return turnresult.Digest(fmt.Appendf(nil, "%s\x00%d\x00%s\x00%s\x00%s\x00%s\x00%s\x00%t\x00%s\x00%s",
		typ, e.Time.UnixNano(), e.NativeMessageID, e.CallID, e.Tool, e.StreamID, e.TurnID, e.IsError, normalizedMatchText(e.MediaText()), sourceURL))
}

const turnResultSchema = `
CREATE TABLE IF NOT EXISTS result_blobs (
    digest TEXT PRIMARY KEY, data BLOB NOT NULL, validated INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS result_assets (
    session TEXT NOT NULL, id TEXT NOT NULL, turn_id TEXT NOT NULL,
    artifact INTEGER NOT NULL, asset TEXT NOT NULL, digest TEXT NOT NULL,
    source TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(session,id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS result_assets_turn ON result_assets(session,turn_id,artifact);
CREATE TABLE IF NOT EXISTS result_outbox (
    session TEXT NOT NULL, turn_id TEXT NOT NULL, kind TEXT NOT NULL, revision INTEGER NOT NULL,
    PRIMARY KEY(session,turn_id,kind)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS result_summary_revisions (
    ref TEXT NOT NULL, turn_id TEXT NOT NULL, revision INTEGER NOT NULL,
    PRIMARY KEY(ref,turn_id)
) WITHOUT ROWID;
`

// NextResultSummaryRevision allocates a strictly monotonic revision for one
// remote (ref, turn) summary upload, surviving outbox deletion, restarts, and
// clock skew so the gateway can reject stale same-generation summary/image
// replays while accepting legitimate content reverts.
func (s *Store) NextResultSummaryRevision(ctx context.Context, refKey, turn string) (int64, error) {
	if refKey == "" || turn == "" {
		return 0, nil
	}
	now := time.Now().UnixNano()
	if now < 1 {
		now = 1
	}
	var rev int64
	err := s.db.QueryRowContext(ctx, `INSERT INTO result_summary_revisions(ref, turn_id, revision) VALUES(?, ?, ?)
		ON CONFLICT(ref, turn_id) DO UPDATE SET revision = MAX(result_summary_revisions.revision + 1, excluded.revision)
		RETURNING revision`, refKey, turn, now).Scan(&rev)
	return rev, err
}

// RebaseResultSummaryRevision raises the local monotonic revision floor for
// (refKey, turn) to at least remoteRevision so a daemon restored from an older
// backup or running behind a skewed clock advances past the gateway's revision
// on its next upload instead of silently losing updates.
func (s *Store) RebaseResultSummaryRevision(ctx context.Context, refKey, turn string, remoteRevision int64) error {
	if refKey == "" || turn == "" || remoteRevision <= 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO result_summary_revisions(ref, turn_id, revision) VALUES(?, ?, ?)
		ON CONFLICT(ref, turn_id) DO UPDATE SET revision = MAX(result_summary_revisions.revision, excluded.revision)`,
		refKey, turn, remoteRevision)
	return err
}

func (s *Store) PutResultAsset(ctx context.Context, session, turn string, artifact bool, asset turnresult.Asset, data []byte) error {
	body, err := json.Marshal(asset)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		digest := ""
		if artifact || len(data) > 0 {
			if data == nil {
				data = []byte{}
			}
			digest = turnresult.Digest(data)
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_blobs(digest,data) VALUES(?,?) ON CONFLICT DO NOTHING`, digest, data); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO result_assets(session,id,turn_id,artifact,asset,digest) VALUES(?,?,?,?,?,?)
			ON CONFLICT(session,id) DO UPDATE SET
			turn_id=CASE WHEN excluded.turn_id='' THEN result_assets.turn_id ELSE excluded.turn_id END,
			asset=CASE WHEN result_assets.digest='' THEN excluded.asset ELSE result_assets.asset END,
			digest=CASE WHEN result_assets.digest='' THEN excluded.digest ELSE result_assets.digest END`,
			session, asset.ID, turn, artifact, string(body), digest)
		return err
	})
}

// PutConversationImageAsset stores or upgrades an image occurrence asset.
// When mirrorSession and mirrorAssetID are non-empty and data is ready, the
// same blob digest is mirrored to the linked native session row inside the
// same transaction so upload backfill can reuse stored bytes even if the
// original file is removed before upload. When replaceDigest is non-empty (used
// to repair or downgrade a specific legacy corrupt cached blob), the existing
// row is overwritten ONLY if its current digest still equals replaceDigest
// (compare-and-swap), preventing a stale downgrade from clobbering a concurrent
// repair. Returns the resulting persisted asset and whether the asset upgraded.
func (s *Store) PutConversationImageAsset(ctx context.Context, session string, ref store.Ref, turn string, asset turnresult.Asset, data []byte, source, mirrorSession, mirrorAssetID string, queueUpload bool, replaceDigest string, expectedNativeGen int64) (turnresult.Asset, bool, error) {
	body, err := json.Marshal(asset)
	if err != nil {
		return turnresult.Asset{}, false, err
	}
	var mirrorBody []byte
	if mirrorSession != "" && mirrorSession != session && mirrorAssetID != "" && len(data) > 0 {
		mirrorAsset := asset
		mirrorAsset.ID = mirrorAssetID
		mirrorBody, err = json.Marshal(mirrorAsset)
		if err != nil {
			return turnresult.Asset{}, false, err
		}
	}
	actual := asset
	upgraded := false
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if expectedNativeGen >= 0 && ref.NativeID != "" {
			var curGen int64
			genErr := tx.QueryRowContext(ctx, `SELECT source_generation FROM sessions WHERE engine=? AND native_id=?`, ref.Engine, ref.NativeID).Scan(&curGen)
			if errors.Is(genErr, sql.ErrNoRows) || (genErr == nil && curGen != expectedNativeGen) {
				return ErrConversationChanged
			}
			if genErr != nil {
				return genErr
			}
		}
		digest := ""
		if len(data) > 0 {
			digest = turnresult.Digest(data)
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_blobs(digest,data,validated) VALUES(?,?,?)
				ON CONFLICT(digest) DO UPDATE SET validated=MAX(result_blobs.validated, excluded.validated)`,
				digest, data, turnresult.ImageValidationVersion); err != nil {
				return err
			}
		}
		var prevDigest, prevAssetRaw string
		prevErr := tx.QueryRowContext(ctx, `SELECT digest, asset FROM result_assets WHERE session=? AND id=?`, session, asset.ID).Scan(&prevDigest, &prevAssetRaw)
		if prevErr != nil && !errors.Is(prevErr, sql.ErrNoRows) {
			return prevErr
		}
		canOverwrite := prevErr != nil || prevDigest == "" || (replaceDigest != "" && prevDigest == replaceDigest)
		downgraded := false
		if canOverwrite {
			upgraded = digest != "" && prevErr == nil && (prevDigest == "" || (replaceDigest != "" && prevDigest == replaceDigest && prevDigest != digest))
			downgraded = digest == "" && prevErr == nil && replaceDigest != "" && prevDigest == replaceDigest
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_assets(session,id,turn_id,artifact,asset,digest,source) VALUES(?1,?2,?3,0,?4,?5,?6)
				ON CONFLICT(session,id) DO UPDATE SET
				turn_id=CASE WHEN excluded.turn_id='' THEN result_assets.turn_id ELSE excluded.turn_id END,
				asset=CASE WHEN result_assets.digest='' OR (?7<>'' AND result_assets.digest=?7) THEN excluded.asset ELSE result_assets.asset END,
				digest=CASE WHEN result_assets.digest='' OR (?7<>'' AND result_assets.digest=?7) THEN excluded.digest ELSE result_assets.digest END,
				source=CASE WHEN result_assets.digest='' OR (?7<>'' AND result_assets.digest=?7) THEN excluded.source ELSE result_assets.source END`,
				session, asset.ID, turn, string(body), digest, source, replaceDigest); err != nil {
				return err
			}
		} else {
			// A concurrent writer already replaced the corrupt digest with a newer
			// valid asset; keep it intact and return the current persisted asset.
			if turn != "" {
				if _, err := tx.ExecContext(ctx, `UPDATE result_assets SET turn_id=CASE WHEN turn_id='' THEN ? ELSE turn_id END WHERE session=? AND id=?`,
					turn, session, asset.ID); err != nil {
					return err
				}
			}
			var existing turnresult.Asset
			if err := json.Unmarshal([]byte(prevAssetRaw), &existing); err == nil && existing.ID != "" {
				actual = existing
			}
		}
		mirrorUpgraded := false
		if len(mirrorBody) > 0 && digest != "" {
			var mirrorPrev, mirrorSource string
			var mirrorValidated int
			mirrorErr := tx.QueryRowContext(ctx, `SELECT a.digest, COALESCE(b.validated,0), a.source FROM result_assets a
				LEFT JOIN result_blobs b ON b.digest=a.digest WHERE a.session=? AND a.id=?`, mirrorSession, mirrorAssetID).Scan(&mirrorPrev, &mirrorValidated, &mirrorSource)
			if mirrorErr != nil && !errors.Is(mirrorErr, sql.ErrNoRows) {
				return mirrorErr
			}
			mirrorAllowed, allowErr := mirrorAllowedForNativeTx(ctx, tx, ref, mirrorSession, source, mirrorSource, mirrorPrev)
			if allowErr != nil {
				return allowErr
			}
			if mirrorAllowed {
				mirrorReplace := mirrorErr == nil && mirrorPrev != "" && ((mirrorSource != "" && source != "" && mirrorSource != source) ||
					(replaceDigest != "" && mirrorPrev == replaceDigest) ||
					(mirrorSource == "" && source != "" && mirrorPrev != digest))
				if mirrorErr == nil && mirrorPrev != "" && !mirrorReplace && mirrorValidated < turnresult.ImageValidationVersion {
					var mirrorData []byte
					if err := tx.QueryRowContext(ctx, `SELECT data FROM result_blobs WHERE digest=?`, mirrorPrev).Scan(&mirrorData); err != nil && !errors.Is(err, sql.ErrNoRows) {
						return err
					}
					if turnresult.Digest(mirrorData) == mirrorPrev && validImageBytes(mirrorData) {
						if _, err := tx.ExecContext(ctx, `UPDATE result_blobs SET validated=MAX(validated, ?) WHERE digest=?`, turnresult.ImageValidationVersion, mirrorPrev); err != nil {
							return err
						}
					} else {
						mirrorReplace = true
					}
				}
				mirrorUpgraded = mirrorErr == nil && (mirrorPrev == "" || (mirrorReplace && mirrorPrev != digest))
				if mirrorReplace {
					if _, err := tx.ExecContext(ctx, `INSERT INTO result_assets(session,id,turn_id,artifact,asset,digest,source) VALUES(?1,?2,?3,0,?4,?5,?6)
						ON CONFLICT(session,id) DO UPDATE SET
						turn_id=CASE WHEN excluded.turn_id='' THEN result_assets.turn_id ELSE excluded.turn_id END,
						asset=CASE WHEN result_assets.digest='' OR result_assets.digest=?7 THEN excluded.asset ELSE result_assets.asset END,
						digest=CASE WHEN result_assets.digest='' OR result_assets.digest=?7 THEN excluded.digest ELSE result_assets.digest END,
						source=CASE WHEN result_assets.digest='' OR result_assets.digest=?7 THEN excluded.source ELSE result_assets.source END`,
						mirrorSession, mirrorAssetID, turn, string(mirrorBody), digest, source, mirrorPrev); err != nil {
						return err
					}
				} else {
					if _, err := tx.ExecContext(ctx, `INSERT INTO result_assets(session,id,turn_id,artifact,asset,digest,source) VALUES(?1,?2,?3,0,?4,?5,?6)
						ON CONFLICT(session,id) DO UPDATE SET
						turn_id=CASE WHEN excluded.turn_id='' THEN result_assets.turn_id ELSE excluded.turn_id END,
						asset=CASE WHEN result_assets.digest='' THEN excluded.asset ELSE result_assets.asset END,
						digest=CASE WHEN result_assets.digest='' THEN excluded.digest ELSE result_assets.digest END,
						source=CASE WHEN result_assets.digest='' OR (result_assets.digest=excluded.digest AND result_assets.source='') THEN excluded.source ELSE result_assets.source END`,
						mirrorSession, mirrorAssetID, turn, string(mirrorBody), digest, source); err != nil {
						return err
					}
				}
			}
		}
		queueSummary := (upgraded || downgraded || mirrorUpgraded) && turn != ""
		if !queueSummary && prevErr != nil && digest != "" && turn != "" {
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_outbox WHERE session=? AND turn_id=? AND kind='summary-missing')`, session, turn).Scan(&queueSummary); err != nil {
				return err
			}
		}
		if queueSummary {
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES(?,?,'summary',?)
				ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=MAX(result_outbox.revision+1, excluded.revision)`,
				session, turn, time.Now().UnixNano()); err != nil {
				return err
			}
		}
		if !queueUpload {
			return nil
		}
		shouldQueue := upgraded || downgraded || mirrorUpgraded
		if !shouldQueue && digest != "" && ref.NativeID != "" {
			nativeKey := ref.Engine + ":" + ref.NativeID
			if nativeKey != session {
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_assets WHERE session=? AND artifact=0 AND digest='')`, nativeKey).Scan(&shouldQueue); err != nil {
					return err
				}
			}
		}
		if !shouldQueue {
			return nil
		}
		return queueUploadedImageHistoryTx(ctx, tx, session, ref)
	})
	return actual, upgraded, err
}

func validImageBytes(data []byte) bool {
	_, err := turnresult.ImageType(data)
	return err == nil
}

// ResultAssetMeta reads asset metadata, blob digest, validation state, and
// recorded source URL without loading the blob bytes.
func (s *Store) ResultAssetMeta(ctx context.Context, session, id string) (string, turnresult.Asset, string, bool, string, error) {
	var turn, body, digest, source string
	var validated int
	err := s.readDB.QueryRowContext(ctx, `SELECT a.turn_id, a.asset, a.digest, COALESCE(b.validated, 0), a.source
		FROM result_assets a LEFT JOIN result_blobs b ON b.digest = a.digest
		WHERE a.session=? AND a.id=?`, session, id).Scan(&turn, &body, &digest, &validated, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return "", turnresult.Asset{}, "", false, "", turnresult.ErrNotFound
	}
	if err != nil {
		return "", turnresult.Asset{}, "", false, "", err
	}
	var asset turnresult.Asset
	if err = json.Unmarshal([]byte(body), &asset); err != nil {
		return "", turnresult.Asset{}, "", false, "", err
	}
	return turn, asset, digest, validated >= turnresult.ImageValidationVersion, source, nil
}

// ResultBlob reads an immutable content-addressed blob directly by its digest.
func (s *Store) ResultBlob(ctx context.Context, digest string) ([]byte, error) {
	if digest == "" {
		return nil, turnresult.ErrNotFound
	}
	var data []byte
	err := s.readDB.QueryRowContext(ctx, `SELECT data FROM result_blobs WHERE digest=?`, digest).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, turnresult.ErrNotFound
	}
	return data, err
}

// MarkResultBlobValidated records that an immutable content-addressed image
// blob has passed strict image validation for the current validator version so
// future reads skip re-decoding.
func (s *Store) MarkResultBlobValidated(ctx context.Context, digest string) error {
	if digest == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE result_blobs SET validated=MAX(validated, ?) WHERE digest=?`, turnresult.ImageValidationVersion, digest)
	return err
}

// SetResultAssetSource backfills or upgrades the recorded source key on legacy
// rows whose source column is empty (or an unpinned raw relative path) using
// compare-and-swap on digest.
func (s *Store) SetResultAssetSource(ctx context.Context, session, id, digest, source string) error {
	if session == "" || id == "" || digest == "" || source == "" {
		return nil
	}
	if _, raw, ok := RelativeSourceCWD(source); ok {
		_, err := s.db.ExecContext(ctx, `UPDATE result_assets SET source=? WHERE session=? AND id=? AND digest=? AND (source='' OR source=?)`,
			source, session, id, digest, raw)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE result_assets SET source=? WHERE session=? AND id=? AND digest=? AND source=''`,
		source, session, id, digest)
	return err
}

type nativeImageSlot struct {
	seq     int64
	offset  int64
	index   int
	imgIdx  int
	id      string
	base    string
	source  string
	alt     string
	turnID  string
	virtual bool
}

type storedAssetRow struct {
	turnID string
	asset  string
	digest string
	source string
}

type nativeAssetSnapshot struct {
	nativeKey                 string
	oldCWD                    string
	sessions                  []string
	syncedConvs               map[string]bool
	sameCWDConvs              map[string]bool
	oldSlots                  []nativeImageSlot
	assets                    map[string]map[string]storedAssetRow
	linkedFallback            map[string]storedAssetRow
	linkedFallbackVerifiedCWD map[string]bool
	validDigests              map[string]bool
}

const relSourcePrefix = "rel:"

// EffectiveImageSource binds relative image paths to their cleaned working
// directory so same-named relative images in different directories cannot share
// cached asset rows across CWD changes or managed/native CWD mismatches.
func EffectiveImageSource(cwd, rawSource string) string {
	if rawSource == "" || !store.IsRelativeImageSource(rawSource) || cwd == "" {
		return rawSource
	}
	return relSourcePrefix + filepath.Clean(cwd) + "\x00" + rawSource
}

// RelativeSourceCWD extracts the pinned working directory and raw relative path
// from a CWD-bound relative source key.
func RelativeSourceCWD(storedSource string) (string, string, bool) {
	if !strings.HasPrefix(storedSource, relSourcePrefix) {
		return "", "", false
	}
	cwd, raw, ok := strings.Cut(storedSource[len(relSourcePrefix):], "\x00")
	if !ok || cwd == "" || raw == "" {
		return "", "", false
	}
	return cwd, raw, true
}

func isRelativeStoredSource(source string) bool {
	if _, _, ok := RelativeSourceCWD(source); ok {
		return true
	}
	return store.IsRelativeImageSource(source)
}

// CacheSourceMatches reports whether a cached result_assets.source value is
// compatible with rawSource and effectiveSource in the current working directory.
func CacheSourceMatches(cachedSource, rawSource, effectiveSource string) bool {
	if cachedSource == "" || rawSource == "" {
		return true
	}
	if effectiveSource != "" && cachedSource == effectiveSource {
		return true
	}
	return cachedSource == rawSource
}

func rowSourceMatches(rowSource, wantSource, cwd string, requirePinnedRelative bool) bool {
	if wantSource == "" {
		return true
	}
	wantEffective := EffectiveImageSource(cwd, wantSource)
	if requirePinnedRelative && store.IsRelativeImageSource(wantSource) && cwd != "" {
		// Require an explicit CWD-bound relative source when reusing across
		// sessions or worker journals so legacy unpinned relative rows from
		// another working directory cannot shadow files in cwd.
		return rowSource == wantEffective
	}
	if rowSource == "" {
		return true
	}
	return CacheSourceMatches(rowSource, wantSource, wantEffective)
}

func mirrorAllowedForNativeTx(ctx context.Context, tx *sql.Tx, ref store.Ref, toSession, srcSource, toSource, toPrev string) (bool, error) {
	if ref.NativeID == "" || toSession != ref.Engine+":"+ref.NativeID {
		return true, nil
	}
	if srcCWD, _, ok := RelativeSourceCWD(srcSource); ok {
		var sessCWD string
		err := tx.QueryRowContext(ctx, `SELECT cwd FROM sessions WHERE engine=? AND native_id=?`, ref.Engine, ref.NativeID).Scan(&sessCWD)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return sessCWD != "" && filepath.Clean(sessCWD) == filepath.Clean(srcCWD), nil
	}
	if store.IsRelativeImageSource(srcSource) {
		// Reject unpinned legacy relative sources when mirroring onto a native
		// session whose CWD may differ.
		return false, nil
	}
	return true, nil
}

func (s *Store) invalidateRelativeAssetsOnCWDChangeTx(ctx context.Context, tx *sql.Tx, key Key, prevCWD string) error {
	if err := backfillNativeAssetSourcesTx(ctx, tx, key, nil); err != nil {
		return err
	}
	nativeKey := key.Engine + ":" + key.NativeID
	evRows, err := tx.QueryContext(ctx, `SELECT `+eventColumns+` FROM events
		WHERE engine=? AND native_id=?
		AND (instr(text,'![')>0 OR instr(text,'Local image files, to read with the Read tool:')>0
			OR instr(output,'![')>0 OR instr(output,'Local image files, to read with the Read tool:')>0
			OR instr(text,'[图片无法读取]')>0 OR instr(text,'[图片未提供可读取的地址]')>0
			OR instr(output,'[图片无法读取]')>0 OR instr(output,'[图片未提供可读取的地址]')>0)
		ORDER BY seq`,
		key.Engine, key.NativeID)
	if err != nil {
		return err
	}
	var events []store.Event
	for evRows.Next() {
		_, ev, err := scanEvent(evRows)
		if err != nil {
			_ = evRows.Close()
			return err
		}
		events = append(events, ev)
	}
	if err = evRows.Err(); err != nil {
		_ = evRows.Close()
		return err
	}
	_ = evRows.Close()

	nativeRelIDs := map[string]struct{}{}
	for _, slot := range extractNativeImageSlots(events) {
		if store.IsRelativeImageSource(slot.source) {
			nativeRelIDs[slot.id] = struct{}{}
		}
	}

	aRows, err := tx.QueryContext(ctx, `SELECT id, source FROM result_assets WHERE session=? AND artifact=0`, nativeKey)
	if err != nil {
		return err
	}
	var deleteNativeIDs []string
	for aRows.Next() {
		var id, src string
		if err = aRows.Scan(&id, &src); err != nil {
			_ = aRows.Close()
			return err
		}
		if src == "" || isRelativeStoredSource(src) {
			deleteNativeIDs = append(deleteNativeIDs, id)
		}
	}
	if err = aRows.Err(); err != nil {
		_ = aRows.Close()
		return err
	}
	_ = aRows.Close()

	if len(nativeRelIDs) == 0 && len(deleteNativeIDs) == 0 {
		// Even when the local store has no relative images, the remote gateway
		// may still hold gateway-only relative images from prevCWD at the
		// current generation. Advance source_generation (without queuing a
		// destructive remote delete) so the metadata WriteBatch triggers
		// gateway-side relative-image invalidation for prevCWD.
		var oldGen int64
		if err := tx.QueryRowContext(ctx, `SELECT source_generation FROM sessions WHERE engine = ? AND native_id = ?`,
			key.Engine, key.NativeID).Scan(&oldGen); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		var newGen int64
		if err := tx.QueryRowContext(ctx, `UPDATE sessions SET source_generation = source_generation + 1, row_dirty = row_dirty + 1
			WHERE engine = ? AND native_id = ? RETURNING source_generation`, key.Engine, key.NativeID).Scan(&newGen); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE conversation_native SET source_generation = ?
			WHERE engine = ? AND native_id = ? AND source_generation = ?`,
			newGen, key.Engine, key.NativeID, oldGen); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE outbox SET source_generation = MAX(source_generation, ?3)
			WHERE kind = 'delete' AND engine = ?1 AND native_id = ?2 AND owner_only = 0`,
			key.Engine, key.NativeID, newGen); err != nil {
			return err
		}
		return nil
	}
	for _, id := range deleteNativeIDs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM result_assets WHERE session=? AND id=? AND artifact=0`, nativeKey, id); err != nil {
			return err
		}
	}
	if len(nativeRelIDs) > 0 {
		seenConv := map[string]struct{}{nativeKey: {}}
		var convs []string
		cRows, err := tx.QueryContext(ctx, `SELECT DISTINCT conversation FROM conversation_native WHERE engine=? AND native_id=?`, key.Engine, key.NativeID)
		if err != nil {
			return err
		}
		for cRows.Next() {
			var conv string
			if err = cRows.Scan(&conv); err != nil {
				_ = cRows.Close()
				return err
			}
			if conv != "" {
				if _, ok := seenConv[conv]; !ok {
					seenConv[conv] = struct{}{}
					convs = append(convs, conv)
				}
			}
		}
		if err = cRows.Err(); err != nil {
			_ = cRows.Close()
			return err
		}
		_ = cRows.Close()
		var managedID string
		if err := tx.QueryRowContext(ctx, `SELECT managed_id FROM sessions WHERE engine=? AND native_id=?`, key.Engine, key.NativeID).Scan(&managedID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if managedID != "" {
			if _, ok := seenConv[managedID]; !ok {
				convs = append(convs, managedID)
			}
		}
		for _, conv := range convs {
			for id := range nativeRelIDs {
				if _, err := tx.ExecContext(ctx, `DELETE FROM result_assets WHERE session=? AND id=? AND artifact=0`, conv, id); err != nil {
					return err
				}
			}
		}
	}
	var oldGen int64
	if err := tx.QueryRowContext(ctx, `SELECT source_generation FROM sessions WHERE engine = ? AND native_id = ?`,
		key.Engine, key.NativeID).Scan(&oldGen); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	var newGen int64
	if err := tx.QueryRowContext(ctx, `UPDATE sessions SET source_generation = source_generation + 1, uploaded_seq = 0, row_dirty = row_dirty + 1
		WHERE engine = ? AND native_id = ? RETURNING source_generation`, key.Engine, key.NativeID).Scan(&newGen); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE conversation_native SET source_generation = ?
		WHERE engine = ? AND native_id = ? AND source_generation = ?`,
		newGen, key.Engine, key.NativeID, oldGen); err != nil {
		return err
	}
	if prevCWD != "" {
		if err := queueDelete(ctx, tx, key, newGen); err != nil {
			return err
		}
	}
	return bumpTurnSummariesTx(ctx, tx, key, s.machine)
}

func eventMayHaveImage(e engine.Event) bool {
	e.Type = engine.NormalizeType(e.Type)
	media := e.MediaText()
	return media != "" && (strings.Contains(media, "![") ||
		strings.Contains(media, "Local image files, to read with the Read tool:") ||
		strings.Contains(media, "[图片无法读取]") ||
		strings.Contains(media, "[图片未提供可读取的地址]"))
}

func extractNativeImageSlots(events []store.Event) []nativeImageSlot {
	var slots []nativeImageSlot
	seen := make(map[[2]int64]struct{}, len(events))
	for _, ev := range events {
		pos := [2]int64{ev.Offset, int64(ev.Index)}
		if _, dup := seen[pos]; dup {
			continue
		}
		seen[pos] = struct{}{}
		ev.Event.Type = engine.NormalizeType(ev.Event.Type)
		_, imgs := engine.MessageParts(ev.Event.MediaText())
		if len(imgs) == 0 {
			continue
		}
		ident := NativeImageIdentity(ev.Offset, ev.Index, ev.Event)
		for i, img := range imgs {
			slots = append(slots, nativeImageSlot{
				offset: ev.Offset,
				index:  ev.Index,
				imgIdx: i,
				id:     ImageOccurrence(ident, i),
				base:   EventImageContentBase(ev.Event, img.Source),
				source: img.Source,
				alt:    img.Alt,
				turnID: ev.Event.TurnID,
			})
		}
	}
	return slots
}

func readyRowAsset(row storedAssetRow) (turnresult.Asset, bool) {
	var parsed turnresult.Asset
	if row.digest == "" || json.Unmarshal([]byte(row.asset), &parsed) != nil || parsed.Status != "ready" {
		return turnresult.Asset{}, false
	}
	return parsed, true
}

func (s *Store) managedRunCWD(id string) string {
	if s.dir == "" || id == "" || strings.ContainsAny(id, `/\:`) {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, id, "metadata.json"))
	if err != nil {
		return ""
	}
	var meta struct {
		CWD string `json:"cwd"`
	}
	if json.Unmarshal(raw, &meta) != nil {
		return ""
	}
	return meta.CWD
}

func (s *Store) managedConvMatchesCWD(ctx context.Context, tx *sql.Tx, conv, managedID, wantCWD string) bool {
	if s.dir == "" || conv == "" || wantCWD == "" {
		return false
	}
	cleanWant := filepath.Clean(wantCWD)
	ids := map[string]struct{}{conv: {}}
	if managedID != "" {
		ids[managedID] = struct{}{}
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT identity FROM conversation_sources WHERE conversation=? AND identity LIKE 'w/%'`, conv)
	if err != nil {
		return false
	}
	for rows.Next() {
		var ident string
		if rows.Scan(&ident) != nil {
			continue
		}
		if rest, ok := strings.CutPrefix(ident, "w/"); ok {
			if runID, _, ok := strings.Cut(rest, "/"); ok && runID != "" {
				ids[runID] = struct{}{}
			}
		}
	}
	_ = rows.Close()
	foundKnown := false
	for id := range ids {
		rcwd := s.managedRunCWD(id)
		if rcwd == "" {
			continue
		}
		if filepath.Clean(rcwd) != cleanWant {
			return false
		}
		foundKnown = true
	}
	return foundKnown
}

func (s *Store) snapshotNativeAssetsTx(ctx context.Context, tx *sql.Tx, key Key) (nativeAssetSnapshot, error) {
	nativeKey := key.Engine + ":" + key.NativeID
	snap := nativeAssetSnapshot{
		nativeKey:                 nativeKey,
		sessions:                  []string{nativeKey},
		syncedConvs:               map[string]bool{},
		sameCWDConvs:              map[string]bool{},
		assets:                    map[string]map[string]storedAssetRow{},
		linkedFallback:            map[string]storedAssetRow{},
		linkedFallbackVerifiedCWD: map[string]bool{},
		validDigests:              map[string]bool{},
	}
	seenSess := map[string]struct{}{nativeKey: {}}
	rows, err := tx.QueryContext(ctx, `SELECT cn.conversation, MAX(CASE WHEN cn.source_generation=s.source_generation THEN 1 ELSE 0 END)
		FROM conversation_native cn
		LEFT JOIN sessions s ON s.engine=cn.engine AND s.native_id=cn.native_id
		WHERE cn.engine=? AND cn.native_id=?
		GROUP BY cn.conversation`,
		key.Engine, key.NativeID)
	if err != nil {
		return snap, err
	}
	for rows.Next() {
		var conv string
		var synced int
		if err = rows.Scan(&conv, &synced); err != nil {
			_ = rows.Close()
			return snap, err
		}
		if conv != "" {
			if synced > 0 {
				snap.syncedConvs[conv] = true
			}
			if _, ok := seenSess[conv]; !ok {
				seenSess[conv] = struct{}{}
				snap.sessions = append(snap.sessions, conv)
			}
		}
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return snap, err
	}
	_ = rows.Close()

	var managedID, oldCWD string
	if err := tx.QueryRowContext(ctx, `SELECT managed_id, cwd FROM sessions WHERE engine=? AND native_id=?`,
		key.Engine, key.NativeID).Scan(&managedID, &oldCWD); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return snap, err
	}
	snap.oldCWD = oldCWD
	if managedID != "" {
		if _, ok := seenSess[managedID]; !ok {
			seenSess[managedID] = struct{}{}
			snap.sessions = append(snap.sessions, managedID)
		}
	}
	if snap.oldCWD != "" {
		for _, sess := range snap.sessions {
			if sess == nativeKey {
				continue
			}
			if s.managedConvMatchesCWD(ctx, tx, sess, managedID, snap.oldCWD) {
				snap.sameCWDConvs[sess] = true
			}
		}
	}

	hasAnyAsset := false
	for _, sess := range snap.sessions {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_assets WHERE session=? AND artifact=0)`, sess).Scan(&exists); err != nil {
			return snap, err
		}
		if exists {
			hasAnyAsset = true
			break
		}
	}
	if !hasAnyAsset {
		return snap, nil
	}

	evRows, err := tx.QueryContext(ctx, `SELECT `+eventColumns+` FROM events
		WHERE engine=? AND native_id=?
		AND (instr(text,'![')>0 OR instr(text,'Local image files, to read with the Read tool:')>0
			OR instr(output,'![')>0 OR instr(output,'Local image files, to read with the Read tool:')>0
			OR instr(text,'[图片无法读取]')>0 OR instr(text,'[图片未提供可读取的地址]')>0
			OR instr(output,'[图片无法读取]')>0 OR instr(output,'[图片未提供可读取的地址]')>0)
		ORDER BY seq`,
		key.Engine, key.NativeID)
	if err != nil {
		return snap, err
	}
	var oldEvents []store.Event
	oldSeqByPos := map[[2]int64]int64{}
	for evRows.Next() {
		seq, ev, err := scanEvent(evRows)
		if err != nil {
			_ = evRows.Close()
			return snap, err
		}
		pos := [2]int64{ev.Offset, int64(ev.Index)}
		if _, exists := oldSeqByPos[pos]; !exists {
			oldSeqByPos[pos] = seq
		}
		oldEvents = append(oldEvents, ev)
	}
	if err = evRows.Err(); err != nil {
		_ = evRows.Close()
		return snap, err
	}
	_ = evRows.Close()

	snap.oldSlots = extractNativeImageSlots(oldEvents)
	for i := range snap.oldSlots {
		pos := [2]int64{snap.oldSlots[i].offset, int64(snap.oldSlots[i].index)}
		snap.oldSlots[i].seq = oldSeqByPos[pos]
	}
	if len(snap.oldSlots) > 0 {
		oldIDs := make(map[string]struct{}, len(snap.oldSlots))
		for _, slot := range snap.oldSlots {
			oldIDs[slot.id] = struct{}{}
		}
		for _, sess := range snap.sessions {
			aRows, err := tx.QueryContext(ctx, `SELECT id, turn_id, asset, digest, source
				FROM result_assets WHERE session=? AND artifact=0`, sess)
			if err != nil {
				return snap, err
			}
			byID := map[string]storedAssetRow{}
			for aRows.Next() {
				var id string
				var row storedAssetRow
				if err = aRows.Scan(&id, &row.turnID, &row.asset, &row.digest, &row.source); err != nil {
					_ = aRows.Close()
					return snap, err
				}
				if _, ok := oldIDs[id]; ok {
					byID[id] = row
				}
			}
			if err = aRows.Err(); err != nil {
				_ = aRows.Close()
				return snap, err
			}
			_ = aRows.Close()
			if len(byID) > 0 {
				snap.assets[sess] = byID
			}
		}
	}

	// Validate stored blobs referenced by old native rows (fast-pathing already
	// validated digests) so a corrupt legacy native cache never masks a valid
	// worker/managed copy during CommitReplacement.
	isValidRow := func(row storedAssetRow, wantSource string, requirePinnedRelative bool) (bool, error) {
		if !rowSourceMatches(row.source, wantSource, snap.oldCWD, requirePinnedRelative) {
			return false, nil
		}
		if _, ok := readyRowAsset(row); !ok {
			return false, nil
		}
		if valid, known := snap.validDigests[row.digest]; known {
			return valid, nil
		}
		var validated int
		err := tx.QueryRowContext(ctx, `SELECT validated FROM result_blobs WHERE digest=?`, row.digest).Scan(&validated)
		if errors.Is(err, sql.ErrNoRows) {
			snap.validDigests[row.digest] = false
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if validated >= turnresult.ImageValidationVersion {
			snap.validDigests[row.digest] = true
			return true, nil
		}
		var data []byte
		if err := tx.QueryRowContext(ctx, `SELECT data FROM result_blobs WHERE digest=?`, row.digest).Scan(&data); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				snap.validDigests[row.digest] = false
				return false, nil
			}
			return false, err
		}
		ok := len(data) > 0 && turnresult.Digest(data) == row.digest && validImageBytes(data)
		snap.validDigests[row.digest] = ok
		if ok {
			if _, err := tx.ExecContext(ctx, `UPDATE result_blobs SET validated=MAX(validated, ?) WHERE digest=?`,
				turnresult.ImageValidationVersion, row.digest); err != nil {
				return false, err
			}
		}
		return ok, nil
	}

	// Pre-validate snapshotted rows so remapNativeAssetsTx knows which rows are valid.
	slotByID := make(map[string]nativeImageSlot, len(snap.oldSlots))
	for _, slot := range snap.oldSlots {
		slotByID[slot.id] = slot
	}
	for sess, byID := range snap.assets {
		for id, row := range byID {
			if _, err := isValidRow(row, slotByID[id].source, sess != nativeKey); err != nil {
				return snap, err
			}
		}
	}

	// Preserve legacy images stored under a synced managed/adopted
	// conversation's worker attachment ID (w/...) linked to old native events
	// via conversation_sources — including legacy plain-text native events whose
	// image references are restored by CommitReplacement.
	if len(snap.syncedConvs) > 0 {
		rowReadyValid := func(row storedAssetRow, wantSource string, requirePinnedRelative bool) bool {
			if !snap.validDigests[row.digest] || !rowSourceMatches(row.source, wantSource, snap.oldCWD, requirePinnedRelative) {
				return false
			}
			_, ok := readyRowAsset(row)
			return ok
		}
		directValidDigest := func(slot nativeImageSlot) string {
			if row, ok := snap.assets[nativeKey][slot.id]; ok && rowReadyValid(row, slot.source, false) {
				return row.digest
			}
			for _, conv := range snap.sessions {
				if conv == nativeKey || !snap.syncedConvs[conv] {
					continue
				}
				if row, ok := snap.assets[conv][slot.id]; ok && rowReadyValid(row, slot.source, true) {
					return row.digest
				}
			}
			return ""
		}
		oldEventByPos := make(map[[2]int64]store.Event, len(oldEvents))
		for _, ev := range oldEvents {
			pos := [2]int64{ev.Offset, int64(ev.Index)}
			if _, ok := oldEventByPos[pos]; !ok {
				oldEventByPos[pos] = ev
			}
		}
		slotIdxByPos := map[[2]int64][]int{}
		for i, slot := range snap.oldSlots {
			pos := [2]int64{slot.offset, int64(slot.index)}
			slotIdxByPos[pos] = append(slotIdxByPos[pos], i)
		}
		seenVirtID := map[string]bool{}
		type linkedConvRow struct {
			identity string
			src      string
			rawEvent string
		}
		for _, conv := range snap.sessions {
			if !snap.syncedConvs[conv] {
				continue
			}
			lRows, err := tx.QueryContext(ctx, `SELECT s.identity, s.source, e.event FROM conversation_sources s
				JOIN conversation_events e ON e.conversation=s.conversation AND e.identity=s.identity
				WHERE s.conversation=? AND s.source LIKE 'n/%' AND e.event<>'' AND instr(e.event,'"attachment_id"')>0
				ORDER BY e.seq`, conv)
			if err != nil {
				return snap, err
			}
			var linked []linkedConvRow
			for lRows.Next() {
				var item linkedConvRow
				if err = lRows.Scan(&item.identity, &item.src, &item.rawEvent); err != nil {
					_ = lRows.Close()
					return snap, err
				}
				linked = append(linked, item)
			}
			if err = lRows.Err(); err != nil {
				_ = lRows.Close()
				return snap, err
			}
			_ = lRows.Close()

			for _, item := range linked {
				var offset int64
				var idx int
				if _, err := fmt.Sscanf(item.src, "n/%d/%d/", &offset, &idx); err != nil {
					continue
				}
				pos := [2]int64{offset, int64(idx)}
				ev, ok := oldEventByPos[pos]
				if !ok {
					ptRows, err := tx.QueryContext(ctx, `SELECT `+eventColumns+` FROM events
						WHERE engine=? AND native_id=? AND file_offset=? AND idx=? LIMIT 1`,
						key.Engine, key.NativeID, offset, idx)
					if err != nil {
						return snap, err
					}
					found := false
					var ptSeq int64
					if ptRows.Next() {
						ptSeq, ev, err = scanEvent(ptRows)
						if err != nil {
							_ = ptRows.Close()
							return snap, err
						}
						found = true
					}
					if err = ptRows.Err(); err != nil {
						_ = ptRows.Close()
						return snap, err
					}
					_ = ptRows.Close()
					if !found {
						continue
					}
					oldEventByPos[pos] = ev
					oldSeqByPos[pos] = ptSeq
				}
				exactSource, err := NativeSourceKey(ev.Offset, ev.Index, ev.Event)
				if err != nil || exactSource != item.src {
					continue
				}
				var convEv engine.Event
				if json.Unmarshal([]byte(item.rawEvent), &convEv) != nil {
					continue
				}
				convEv.Type = engine.NormalizeType(convEv.Type)
				_, convImgs := engine.MessageParts(convEv.MediaText())
				if len(convImgs) == 0 {
					continue
				}
				cwdMatched := false
				if snap.oldCWD != "" {
					if rest, ok := strings.CutPrefix(item.identity, "w/"); ok {
						if runID, _, ok := strings.Cut(rest, "/"); ok && runID != "" {
							if rcwd := s.managedRunCWD(runID); rcwd != "" && filepath.Clean(rcwd) == filepath.Clean(snap.oldCWD) {
								cwdMatched = true
							}
						}
					} else if snap.sameCWDConvs[conv] {
						cwdMatched = true
					}
				}
				type convImgResult struct {
					loaded bool
					row    storedAssetRow
					ok     bool
				}
				convCache := make([]convImgResult, len(convImgs))
				loadConvImg := func(convIdx int, wantSource string) (storedAssetRow, bool, error) {
					if convIdx < 0 || convIdx >= len(convImgs) || convImgs[convIdx].Source != wantSource {
						return storedAssetRow{}, false, nil
					}
					if convCache[convIdx].loaded {
						return convCache[convIdx].row, convCache[convIdx].ok, nil
					}
					convCache[convIdx].loaded = true
					partIdx := convImgs[convIdx].Part
					if partIdx < 0 || partIdx >= len(convEv.Parts) {
						return storedAssetRow{}, false, nil
					}
					attID := convEv.Parts[partIdx].AttachmentID
					if attID == "" {
						return storedAssetRow{}, false, nil
					}
					var row storedAssetRow
					aErr := tx.QueryRowContext(ctx, `SELECT turn_id, asset, digest, source FROM result_assets
						WHERE session=? AND id=? AND artifact=0 AND digest<>''`, conv, attID).Scan(&row.turnID, &row.asset, &row.digest, &row.source)
					if errors.Is(aErr, sql.ErrNoRows) {
						return storedAssetRow{}, false, nil
					}
					if aErr != nil {
						return storedAssetRow{}, false, aErr
					}
					valid, vErr := isValidRow(row, wantSource, !cwdMatched)
					if vErr != nil || !valid {
						return storedAssetRow{}, false, vErr
					}
					convCache[convIdx].row, convCache[convIdx].ok = row, true
					return row, true, nil
				}

				natSlotIdxsByURL := map[string][]int{}
				for _, si := range slotIdxByPos[pos] {
					src := snap.oldSlots[si].source
					if src != "" {
						natSlotIdxsByURL[src] = append(natSlotIdxsByURL[src], si)
					}
				}
				var urlOrder []string
				convIdxsByURL := map[string][]int{}
				for ci, cimg := range convImgs {
					if cimg.Source == "" {
						continue
					}
					if _, exists := convIdxsByURL[cimg.Source]; !exists {
						urlOrder = append(urlOrder, cimg.Source)
					}
					convIdxsByURL[cimg.Source] = append(convIdxsByURL[cimg.Source], ci)
				}
				evSeq := oldSeqByPos[pos]
				for _, srcURL := range urlOrder {
					natIdxs := natSlotIdxsByURL[srcURL]
					convIdxs := convIdxsByURL[srcURL]
					if len(natIdxs) == 0 {
						// Plain-text or placeholder-only old native event: emit a
						// virtual slot for every worker occurrence (including missing
						// ones) so positional order is preserved when CommitReplacement
						// restores images.
						for _, ci := range convIdxs {
							virtID := fmt.Sprintf("linked/%d/%d/%d", ev.Offset, ev.Index, ci)
							if !seenVirtID[virtID] {
								seenVirtID[virtID] = true
								snap.oldSlots = append(snap.oldSlots, nativeImageSlot{
									seq:     evSeq,
									offset:  ev.Offset,
									index:   ev.Index,
									imgIdx:  ci,
									id:      virtID,
									base:    EventImageContentBase(ev.Event, srcURL),
									source:  srcURL,
									alt:     convImgs[ci].Alt,
									turnID:  ev.Event.TurnID,
									virtual: true,
								})
							}
							if _, already := snap.linkedFallback[virtID]; !already {
								row, ok, err := loadConvImg(ci, srcURL)
								if err != nil {
									return snap, err
								}
								if ok {
									snap.linkedFallback[virtID] = row
									if cwdMatched {
										snap.linkedFallbackVerifiedCWD[virtID] = true
									}
								}
							}
						}
						continue
					}
					// Map old native slots against worker occurrences with digest-first
					// priority: (1) exact index + matching direct valid digest,
					// (2) matching direct valid digest, (3) exact index, (4) earliest
					// unused worker index. This preserves every verified worker digest
					// whether native has equal, more, or fewer occurrences than worker.
					// When worker has strictly more occurrences, remap native slot
					// indices into worker coordinates and emit virtual slots for all
					// remaining worker occurrences (including missing ones).
					pairedCI := make([]int, len(natIdxs))
					for i := range pairedCI {
						pairedCI[i] = -1
					}
					usedCI := map[int]bool{}
					natAlts := map[string]bool{}
					natAltTotal := map[string]int{}
					remainingNatAlt := map[string]int{}
					for _, si := range natIdxs {
						alt := snap.oldSlots[si].alt
						natAlts[alt] = true
						natAltTotal[alt]++
						remainingNatAlt[alt]++
					}
					convAltTotal := map[string]int{}
					unusedConvAlt := map[string]int{}
					for _, ci := range convIdxs {
						alt := convImgs[ci].Alt
						convAltTotal[alt]++
						unusedConvAlt[alt]++
					}
					assignPair := func(k, ci int) {
						pairedCI[k] = ci
						usedCI[ci] = true
						remainingNatAlt[snap.oldSlots[natIdxs[k]].alt]--
						unusedConvAlt[convImgs[ci].Alt]--
					}
					isUnpinnedRelativeNative := func(slot nativeImageSlot) bool {
						if !store.IsRelativeImageSource(slot.source) || snap.oldCWD == "" {
							return false
						}
						row, ok := snap.assets[nativeKey][slot.id]
						return ok && rowReadyValid(row, slot.source, false) && row.source != EffectiveImageSource(snap.oldCWD, slot.source)
					}
					altConflict := func(slot nativeImageSlot, candAlt string) bool {
						wantAlt := slot.alt
						if wantAlt == candAlt {
							return false
						}
						if unusedConvAlt[candAlt] <= remainingNatAlt[candAlt] {
							return true
						}
						if natAlts[candAlt] && unusedConvAlt[wantAlt] > 0 {
							return true
						}
						// Do not merge an already-valid pinned native slot into a
						// different worker alt just because bytes happen to match;
						// keep the native slot under its own alt and preserve the
						// worker slot as a virtual slot.
						if directValidDigest(slot) != "" && !isUnpinnedRelativeNative(slot) {
							return true
						}
						return false
					}
					// Pass 1: exact same index AND matching direct valid digest,
					// without stealing a worker occurrence whose distinct non-empty
					// alt belongs to another native slot (or leaving this slot's
					// own labeled worker slot orphaned).
					for k, si := range natIdxs {
						slot := snap.oldSlots[si]
						wantDigest := directValidDigest(slot)
						if wantDigest == "" {
							continue
						}
						imgIdx := slot.imgIdx
						for _, ci := range convIdxs {
							if ci != imgIdx || usedCI[ci] || altConflict(slot, convImgs[ci].Alt) {
								continue
							}
							row, ok, err := loadConvImg(ci, srcURL)
							if err != nil {
								return snap, err
							}
							if ok && row.digest == wantDigest {
								assignPair(k, ci)
								break
							}
						}
					}
					// Pass 2: direct valid digest match (before raw-index fallback
					// so a shifted or missing native slot cannot drop a worker slot
					// owning another verified digest), without stealing a worker
					// occurrence whose distinct non-empty alt belongs to another
					// native slot.
					for k, si := range natIdxs {
						if pairedCI[k] >= 0 {
							continue
						}
						slot := snap.oldSlots[si]
						wantDigest := directValidDigest(slot)
						if wantDigest == "" {
							continue
						}
						for _, ci := range convIdxs {
							if usedCI[ci] || altConflict(slot, convImgs[ci].Alt) {
								continue
							}
							row, ok, err := loadConvImg(ci, srcURL)
							if err != nil {
								return snap, err
							}
							if ok && row.digest == wantDigest {
								assignPair(k, ci)
								break
							}
						}
					}
					// Pass 2.5: matching alt text (including empty alt) before
					// raw-index fallback, preferring exact index among same-alt
					// candidates. Do not consume a worker slot whose verified
					// digest differs from an already-valid pinned native slot:
					// keeping the worker slot unpaired lets it survive as a
					// virtual slot if a merged event contains both images, while
					// real-over-virtual scoring still keeps the native image when
					// only one occurrence exists.
					distinctVerifiedWorker := func(slot nativeImageSlot, ci int) (bool, error) {
						wantDigest := directValidDigest(slot)
						if wantDigest == "" || isUnpinnedRelativeNative(slot) {
							return false, nil
						}
						row, ok, err := loadConvImg(ci, srcURL)
						if err != nil {
							return false, err
						}
						return ok && row.digest != wantDigest, nil
					}
					workerVerified := func(ci int) (bool, error) {
						_, ok, err := loadConvImg(ci, srcURL)
						return ok, err
					}
					// Pass 2.5a: exact index with matching alt when the native
					// slot is ready or the worker candidate carries verified bytes.
					for k, si := range natIdxs {
						if pairedCI[k] >= 0 {
							continue
						}
						slot := snap.oldSlots[si]
						imgIdx := slot.imgIdx
						wantAlt := slot.alt
						nativeReady := directValidDigest(slot) != ""
						for _, ci := range convIdxs {
							if ci != imgIdx || usedCI[ci] || convImgs[ci].Alt != wantAlt {
								continue
							}
							if !nativeReady {
								ok, err := workerVerified(ci)
								if err != nil {
									return snap, err
								}
								if !ok {
									continue
								}
							}
							diff, err := distinctVerifiedWorker(slot, ci)
							if err != nil {
								return snap, err
							}
							if diff {
								continue
							}
							assignPair(k, ci)
							break
						}
					}
					// Pass 2.5b: let missing native slots claim an available
					// verified same-alt worker candidate before pairing with
					// missing worker placeholders.
					for k, si := range natIdxs {
						if pairedCI[k] >= 0 {
							continue
						}
						slot := snap.oldSlots[si]
						if directValidDigest(slot) != "" && !isUnpinnedRelativeNative(slot) {
							continue
						}
						wantAlt := slot.alt
						for _, ci := range convIdxs {
							if usedCI[ci] || convImgs[ci].Alt != wantAlt {
								continue
							}
							ok, err := workerVerified(ci)
							if err != nil {
								return snap, err
							}
							if !ok {
								continue
							}
							assignPair(k, ci)
							break
						}
					}
					// Pass 2.5c: exact index with matching alt for remaining pairs.
					for k, si := range natIdxs {
						if pairedCI[k] >= 0 {
							continue
						}
						slot := snap.oldSlots[si]
						imgIdx := slot.imgIdx
						wantAlt := slot.alt
						for _, ci := range convIdxs {
							if ci != imgIdx || usedCI[ci] || convImgs[ci].Alt != wantAlt {
								continue
							}
							diff, err := distinctVerifiedWorker(slot, ci)
							if err != nil {
								return snap, err
							}
							if diff {
								continue
							}
							assignPair(k, ci)
							break
						}
					}
					// Pass 2.5d: any index with matching alt for remaining pairs.
					for k, si := range natIdxs {
						if pairedCI[k] >= 0 {
							continue
						}
						slot := snap.oldSlots[si]
						wantAlt := slot.alt
						for _, ci := range convIdxs {
							if usedCI[ci] || convImgs[ci].Alt != wantAlt {
								continue
							}
							diff, err := distinctVerifiedWorker(slot, ci)
							if err != nil {
								return snap, err
							}
							if diff {
								continue
							}
							assignPair(k, ci)
							break
						}
					}
					// Pass 3: exact same index for remaining missing native slots,
					// without cross-pairing two distinct non-empty alt labels.
					for k, si := range natIdxs {
						slot := snap.oldSlots[si]
						if pairedCI[k] >= 0 || directValidDigest(slot) != "" {
							continue
						}
						imgIdx := slot.imgIdx
						wantAlt := slot.alt
						for _, ci := range convIdxs {
							candAlt := convImgs[ci].Alt
							if ci != imgIdx || usedCI[ci] || altConflict(slot, candAlt) {
								continue
							}
							if wantAlt != "" && candAlt != "" && wantAlt != candAlt {
								continue
							}
							assignPair(k, ci)
							break
						}
					}
					// Pass 4: earliest unused worker index for remaining missing
					// native slots (never consuming an unrelated worker occurrence
					// for an already-valid native slot whose alt and digest both
					// differ, and never cross-pairing two distinct non-empty alts).
					for k, si := range natIdxs {
						slot := snap.oldSlots[si]
						if pairedCI[k] >= 0 || directValidDigest(slot) != "" {
							continue
						}
						wantAlt := slot.alt
						for _, ci := range convIdxs {
							candAlt := convImgs[ci].Alt
							if usedCI[ci] || altConflict(slot, candAlt) {
								continue
							}
							if wantAlt != "" && candAlt != "" && wantAlt != candAlt {
								continue
							}
							assignPair(k, ci)
							break
						}
					}
					for k, si := range natIdxs {
						ci := pairedCI[k]
						if ci < 0 {
							continue
						}
						candAlt := convImgs[ci].Alt
						if len(natIdxs) < len(convIdxs) || convAltTotal[candAlt] > natAltTotal[candAlt] {
							snap.oldSlots[si].imgIdx = ci
							if len(natIdxs) < len(convIdxs) {
								snap.oldSlots[si].alt = candAlt
							}
						}
						slot := snap.oldSlots[si]
						if directValidDigest(slot) == "" || isUnpinnedRelativeNative(slot) {
							if _, already := snap.linkedFallback[slot.id]; !already || (cwdMatched && !snap.linkedFallbackVerifiedCWD[slot.id]) {
								row, ok, err := loadConvImg(ci, srcURL)
								if err != nil {
									return snap, err
								}
								if ok {
									snap.linkedFallback[slot.id] = row
									if cwdMatched {
										snap.linkedFallbackVerifiedCWD[slot.id] = true
									}
								}
							}
						}
					}
					for _, ci := range convIdxs {
						if usedCI[ci] {
							continue
						}
						candAlt := convImgs[ci].Alt
						row, hasVerified, err := loadConvImg(ci, srcURL)
						if err != nil {
							return snap, err
						}
						if len(natIdxs) >= len(convIdxs) && natAltTotal[candAlt] >= convAltTotal[candAlt] && !hasVerified {
							continue
						}
						virtID := fmt.Sprintf("linked/%d/%d/%d", ev.Offset, ev.Index, ci)
						if !seenVirtID[virtID] {
							seenVirtID[virtID] = true
							snap.oldSlots = append(snap.oldSlots, nativeImageSlot{
								seq:     evSeq,
								offset:  ev.Offset,
								index:   ev.Index,
								imgIdx:  ci,
								id:      virtID,
								base:    EventImageContentBase(ev.Event, srcURL),
								source:  srcURL,
								alt:     convImgs[ci].Alt,
								turnID:  ev.Event.TurnID,
								virtual: true,
							})
						}
						if hasVerified {
							if _, already := snap.linkedFallback[virtID]; !already || (cwdMatched && !snap.linkedFallbackVerifiedCWD[virtID]) {
								snap.linkedFallback[virtID] = row
								if cwdMatched {
									snap.linkedFallbackVerifiedCWD[virtID] = true
								}
							}
						}
					}
				}
			}
		}
	}
	slices.SortFunc(snap.oldSlots, func(a, b nativeImageSlot) int {
		return cmp.Or(
			cmp.Compare(a.seq, b.seq),
			cmp.Compare(a.offset, b.offset),
			cmp.Compare(a.index, b.index),
			cmp.Compare(a.imgIdx, b.imgIdx),
		)
	})
	return snap, nil
}

func alignImageSlots(oldSlots, newSlots []nativeImageSlot) [][2]int {
	m, n := len(oldSlots), len(newSlots)
	if m == 0 || n == 0 {
		return nil
	}
	firstAlt := oldSlots[0].alt
	uniformAlt := true
	for _, slot := range oldSlots {
		if slot.alt != firstAlt {
			uniformAlt = false
			break
		}
	}
	if uniformAlt {
		for _, slot := range newSlots {
			if slot.alt != firstAlt {
				uniformAlt = false
				break
			}
		}
	}
	if uniformAlt {
		return alignImageSlotsMonotonic(oldSlots, newSlots)
	}
	// Group by alt text first so deleting, reordering, or appending sibling
	// references to the same URL never cross-assigns distinct labeled images.
	oldByAlt := map[string][]int{}
	newByAlt := map[string][]int{}
	var altOrder []string
	for i, slot := range oldSlots {
		if _, seen := oldByAlt[slot.alt]; !seen {
			altOrder = append(altOrder, slot.alt)
		}
		oldByAlt[slot.alt] = append(oldByAlt[slot.alt], i)
	}
	for j, slot := range newSlots {
		newByAlt[slot.alt] = append(newByAlt[slot.alt], j)
	}
	usedOld := make([]bool, m)
	usedNew := make([]bool, n)
	var pairs [][2]int
	for _, alt := range altOrder {
		oIdxs := oldByAlt[alt]
		nIdxs := newByAlt[alt]
		if len(nIdxs) == 0 {
			continue
		}
		subOld := make([]nativeImageSlot, len(oIdxs))
		for i, oi := range oIdxs {
			subOld[i] = oldSlots[oi]
		}
		subNew := make([]nativeImageSlot, len(nIdxs))
		for j, ni := range nIdxs {
			subNew[j] = newSlots[ni]
		}
		for _, p := range alignImageSlotsMonotonic(subOld, subNew) {
			oi, ni := oIdxs[p[0]], nIdxs[p[1]]
			pairs = append(pairs, [2]int{oi, ni})
			usedOld[oi] = true
			usedNew[ni] = true
		}
	}
	matchedByAlt := len(pairs) > 0
	var remOldIdxs, remNewIdxs []int
	for i := range m {
		if !usedOld[i] {
			if matchedByAlt && oldSlots[i].virtual {
				continue
			}
			remOldIdxs = append(remOldIdxs, i)
		}
	}
	for j := range n {
		if !usedNew[j] {
			remNewIdxs = append(remNewIdxs, j)
		}
	}
	if len(remOldIdxs) > 0 && len(remNewIdxs) > 0 {
		remOld := make([]nativeImageSlot, len(remOldIdxs))
		for i, oi := range remOldIdxs {
			remOld[i] = oldSlots[oi]
		}
		remNew := make([]nativeImageSlot, len(remNewIdxs))
		for j, ni := range remNewIdxs {
			remNew[j] = newSlots[ni]
		}
		for _, p := range alignImageSlotsMonotonic(remOld, remNew) {
			oi, ni := remOldIdxs[p[0]], remNewIdxs[p[1]]
			if matchedByAlt && oldSlots[oi].virtual && oldSlots[oi].alt != newSlots[ni].alt {
				continue
			}
			if matchedByAlt && oldSlots[oi].alt != "" && newSlots[ni].alt != "" && oldSlots[oi].alt != newSlots[ni].alt {
				continue
			}
			pairs = append(pairs, [2]int{oi, ni})
		}
	}
	slices.SortFunc(pairs, func(x, y [2]int) int {
		return x[1] - y[1]
	})
	return pairs
}

func alignImageSlotsMonotonic(oldSlots, newSlots []nativeImageSlot) [][2]int {
	m, n := len(oldSlots), len(newSlots)
	if m == 0 || n == 0 {
		return nil
	}
	if m == n {
		pairs := make([][2]int, m)
		for i := range m {
			pairs[i] = [2]int{i, i}
		}
		return pairs
	}
	swapped := false
	a, b := oldSlots, newSlots
	if m < n {
		a, b = newSlots, oldSlots
		m, n = n, m
		swapped = true
	}
	slack := m - n
	const maxDPStates = 1_000_000
	if int64(n)*int64(slack+1) > maxDPStates {
		pairs := make([][2]int, n)
		for i := range n {
			pairs[i] = [2]int{i, i}
		}
		return pairs
	}
	type score struct {
		real  int
		exact int
		dist  uint64
	}
	better := func(x, y score) bool {
		if x.real != y.real {
			return x.real > y.real
		}
		if x.exact != y.exact {
			return x.exact > y.exact
		}
		return x.dist < y.dist
	}
	absDiff := func(x, y int64) uint64 {
		if x >= y {
			return uint64(x - y)
		}
		return uint64(y - x)
	}
	addSat := func(x, y uint64) uint64 {
		if ^uint64(0)-x < y {
			return ^uint64(0)
		}
		return x + y
	}
	cols := slack + 1
	dp := make([]score, (n+1)*cols)
	use := make([]bool, (n+1)*cols)
	for j := 1; j <= n; j++ {
		for s := 0; s <= slack; s++ {
			ai := j - 1 + s
			bi := j - 1
			prev := dp[(j-1)*cols+s]
			stepDist := addSat(
				addSat(absDiff(a[ai].offset, b[bi].offset), absDiff(int64(a[ai].index), int64(b[bi].index))),
				absDiff(int64(a[ai].imgIdx), int64(b[bi].imgIdx)),
			)
			cand := score{
				real:  prev.real,
				exact: prev.exact,
				dist:  addSat(prev.dist, stepDist),
			}
			if !swapped && !a[ai].virtual {
				cand.real++
			}
			if a[ai].offset == b[bi].offset && a[ai].index == b[bi].index && a[ai].imgIdx == b[bi].imgIdx {
				cand.exact++
			}
			if s == 0 {
				dp[j*cols+s] = cand
				use[j*cols+s] = true
				continue
			}
			skipScore := dp[j*cols+(s-1)]
			if better(cand, skipScore) {
				dp[j*cols+s] = cand
				use[j*cols+s] = true
			} else {
				dp[j*cols+s] = skipScore
				use[j*cols+s] = false
			}
		}
	}
	pairs := make([][2]int, n)
	j, s := n, slack
	for j > 0 {
		if use[j*cols+s] {
			ai := j - 1 + s
			bi := j - 1
			if swapped {
				pairs[bi] = [2]int{bi, ai}
			} else {
				pairs[bi] = [2]int{ai, bi}
			}
			j--
		} else {
			s--
		}
	}
	return pairs
}

func remapNativeAssetsTx(ctx context.Context, tx *sql.Tx, key Key, snap nativeAssetSnapshot, newEvents []store.Event) error {
	if len(snap.oldSlots) == 0 || (len(snap.assets) == 0 && len(snap.linkedFallback) == 0) {
		return nil
	}
	var newCWD string
	if err := tx.QueryRowContext(ctx, `SELECT cwd FROM sessions WHERE engine=? AND native_id=?`,
		key.Engine, key.NativeID).Scan(&newCWD); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	cwdChanged := snap.oldCWD != "" && newCWD != "" && filepath.Clean(snap.oldCWD) != filepath.Clean(newCWD)
	newSlots := extractNativeImageSlots(newEvents)

	rowReadyValid := func(row storedAssetRow, wantSource string, requirePinnedRelative bool) bool {
		if !snap.validDigests[row.digest] || !rowSourceMatches(row.source, wantSource, snap.oldCWD, requirePinnedRelative) {
			return false
		}
		_, ok := readyRowAsset(row)
		return ok
	}
	findRow := func(sess string, oldSlot nativeImageSlot) (storedAssetRow, bool, bool) {
		unpinnedRel := func(row storedAssetRow) bool {
			return store.IsRelativeImageSource(oldSlot.source) && snap.oldCWD != "" &&
				row.source != EffectiveImageSource(snap.oldCWD, oldSlot.source)
		}
		if sess == snap.nativeKey {
			nativeRow, hasNative := snap.assets[sess][oldSlot.id]
			if hasNative && !rowReadyValid(nativeRow, oldSlot.source, false) {
				hasNative = false
			}
			if hasNative && !unpinnedRel(nativeRow) {
				return nativeRow, false, true
			}
			for _, other := range snap.sessions {
				if other == sess || !snap.syncedConvs[other] {
					continue
				}
				if row, ok := snap.assets[other][oldSlot.id]; ok && rowReadyValid(row, oldSlot.source, !snap.sameCWDConvs[other]) {
					return row, snap.sameCWDConvs[other], true
				}
			}
			if row, ok := snap.linkedFallback[oldSlot.id]; ok && rowReadyValid(row, oldSlot.source, !snap.linkedFallbackVerifiedCWD[oldSlot.id]) {
				return row, snap.linkedFallbackVerifiedCWD[oldSlot.id], true
			}
			if hasNative {
				return nativeRow, false, true
			}
			return storedAssetRow{}, false, false
		}
		if row, ok := snap.assets[sess][oldSlot.id]; ok && rowReadyValid(row, oldSlot.source, !snap.sameCWDConvs[sess]) {
			return row, snap.sameCWDConvs[sess], true
		}
		return storedAssetRow{}, false, false
	}

	oldByBase := map[string][]nativeImageSlot{}
	for _, slot := range snap.oldSlots {
		if slot.source == "" || (cwdChanged && store.IsRelativeImageSource(slot.source)) {
			continue
		}
		oldByBase[slot.base] = append(oldByBase[slot.base], slot)
	}
	newByBase := map[string][]nativeImageSlot{}
	for _, slot := range newSlots {
		if slot.source == "" {
			continue
		}
		newByBase[slot.base] = append(newByBase[slot.base], slot)
	}

	type slotMatch struct {
		oldSlot nativeImageSlot
		newSlot nativeImageSlot
	}
	var matches []slotMatch
	for base, oldGroup := range oldByBase {
		newGroup := newByBase[base]
		if len(newGroup) == 0 {
			continue
		}
		for _, pair := range alignImageSlots(oldGroup, newGroup) {
			matches = append(matches, slotMatch{
				oldSlot: oldGroup[pair[0]],
				newSlot: newGroup[pair[1]],
			})
		}
	}

	for _, sess := range snap.sessions {
		oldRows := snap.assets[sess]
		nextRows := map[string]storedAssetRow{}
		for _, m := range matches {
			row, verifiedCWD, ok := findRow(sess, m.oldSlot)
			if !ok {
				continue
			}
			var asset turnresult.Asset
			if err := json.Unmarshal([]byte(row.asset), &asset); err != nil {
				continue
			}
			if asset.Status != "ready" {
				continue
			}
			asset.ID = m.newSlot.id
			body, err := json.Marshal(asset)
			if err != nil {
				return err
			}
			turnID := row.turnID
			if m.newSlot.turnID != "" {
				turnID = m.newSlot.turnID
			}
			src := row.source
			if verifiedCWD && store.IsRelativeImageSource(m.newSlot.source) && snap.oldCWD != "" {
				// The producing managed run's immutable CWD was verified equal
				// to snap.oldCWD; bind the restored relative source to that CWD
				// so a mixed-CWD conversation does not reject it on upload.
				src = EffectiveImageSource(snap.oldCWD, m.newSlot.source)
			} else if src == "" {
				// Keep unverified legacy relative sources unpinned until
				// verified against disk in materializeImages.
				src = m.newSlot.source
			}
			nextRows[m.newSlot.id] = storedAssetRow{
				turnID: turnID,
				asset:  string(body),
				digest: row.digest,
				source: src,
			}
		}
		for oldID, oldRow := range oldRows {
			if nextRow, ok := nextRows[oldID]; ok {
				if nextRow == oldRow {
					delete(nextRows, oldID)
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM result_assets WHERE session=? AND id=? AND artifact=0`, sess, oldID); err != nil {
				return err
			}
		}
		for newID, row := range nextRows {
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_assets(session,id,turn_id,artifact,asset,digest,source)
				VALUES(?,?,?,0,?,?,?)
				ON CONFLICT(session,id) DO UPDATE SET
				turn_id=excluded.turn_id,
				asset=excluded.asset,
				digest=excluded.digest,
				source=excluded.source
				WHERE result_assets.artifact=0`,
				sess, newID, row.turnID, row.asset, row.digest, row.source); err != nil {
				return err
			}
		}
	}
	return nil
}

// LegacyAssetSource infers the original image source URL for a legacy
// result_assets row whose source column is empty by inspecting previously
// persisted conversation_events or native events in SQLite without touching
// the filesystem.
func (s *Store) LegacyAssetSource(ctx context.Context, session, id string) (string, error) {
	if session == "" || id == "" {
		return "", nil
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT event FROM conversation_events
		WHERE conversation=? AND event<>'' AND instr(event, ?)>0`, session, id)
	if err != nil {
		return "", err
	}
	var rawEvents []string
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			_ = rows.Close()
			return "", err
		}
		rawEvents = append(rawEvents, raw)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return "", err
	}
	_ = rows.Close()
	for _, raw := range rawEvents {
		var ev engine.Event
		if json.Unmarshal([]byte(raw), &ev) != nil {
			continue
		}
		_, imgs := engine.MessageParts(ev.MediaText())
		for _, img := range imgs {
			if img.Part >= 0 && img.Part < len(ev.Parts) && ev.Parts[img.Part].AttachmentID == id && img.Source != "" {
				return img.Source, nil
			}
		}
	}
	ref, err := store.ParseLocalRef(session)
	if err != nil {
		return "", nil
	}
	evRows, err := s.readDB.QueryContext(ctx, `SELECT `+eventColumns+` FROM events
		WHERE engine=? AND native_id=?
		AND (instr(text,'![')>0 OR instr(text,'Local image files, to read with the Read tool:')>0
			OR instr(output,'![')>0 OR instr(output,'Local image files, to read with the Read tool:')>0)`,
		ref.Engine, ref.NativeID)
	if err != nil {
		return "", err
	}
	var events []store.Event
	for evRows.Next() {
		_, ev, err := scanEvent(evRows)
		if err != nil {
			_ = evRows.Close()
			return "", err
		}
		events = append(events, ev)
	}
	if err = evRows.Err(); err != nil {
		_ = evRows.Close()
		return "", err
	}
	_ = evRows.Close()
	for _, ev := range events {
		ev.Event.Type = engine.NormalizeType(ev.Event.Type)
		_, imgs := engine.MessageParts(ev.Event.MediaText())
		if len(imgs) == 0 {
			continue
		}
		ident := NativeImageIdentity(ev.Offset, ev.Index, ev.Event)
		for i, img := range imgs {
			if img.Source != "" && ImageOccurrence(ident, i) == id {
				return img.Source, nil
			}
		}
	}
	return "", nil
}

func (s *Store) backfillLegacyAssetSources(ctx context.Context) error {
	var hasEmpty bool
	if err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_assets WHERE artifact=0 AND source='')`).Scan(&hasEmpty); err != nil || !hasEmpty {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT session, id FROM result_assets WHERE artifact=0 AND source=''`)
		if err != nil {
			return err
		}
		missing := map[string]map[string]struct{}{}
		for rows.Next() {
			var sess, id string
			if err = rows.Scan(&sess, &id); err != nil {
				_ = rows.Close()
				return err
			}
			if missing[sess] == nil {
				missing[sess] = map[string]struct{}{}
			}
			missing[sess][id] = struct{}{}
		}
		if err = rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		for sess, ids := range missing {
			ceRows, err := tx.QueryContext(ctx, `SELECT event FROM conversation_events
				WHERE conversation=? AND event<>'' AND instr(event, '"attachment_id"')>0
				ORDER BY seq`, sess)
			if err != nil {
				return err
			}
			var rawEvents []string
			for ceRows.Next() {
				var raw string
				if err = ceRows.Scan(&raw); err != nil {
					_ = ceRows.Close()
					return err
				}
				rawEvents = append(rawEvents, raw)
			}
			if err = ceRows.Err(); err != nil {
				_ = ceRows.Close()
				return err
			}
			_ = ceRows.Close()
			updates := map[string]string{}
			for _, raw := range rawEvents {
				var ev engine.Event
				if json.Unmarshal([]byte(raw), &ev) != nil {
					continue
				}
				ev.Type = engine.NormalizeType(ev.Type)
				_, imgs := engine.MessageParts(ev.MediaText())
				for _, img := range imgs {
					if img.Part < 0 || img.Part >= len(ev.Parts) || img.Source == "" {
						continue
					}
					attID := ev.Parts[img.Part].AttachmentID
					if _, ok := ids[attID]; ok {
						// Do not fabricate a CWD-bound relative key during startup
						// backfill: the legacy DB may already have changed CWD
						// after caching the blob.
						updates[attID] = img.Source
					}
				}
			}
			for id, src := range updates {
				if _, err := tx.ExecContext(ctx, `UPDATE result_assets SET source=? WHERE session=? AND id=? AND source=''`, src, sess, id); err != nil {
					return err
				}
				delete(ids, id)
			}
			if len(ids) > 0 {
				if ref, err := store.ParseLocalRef(sess); err == nil {
					if err := backfillNativeAssetSourcesTx(ctx, tx, Key{Engine: ref.Engine, NativeID: ref.NativeID}, ids); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

func backfillNativeAssetSourcesTx(ctx context.Context, tx *sql.Tx, key Key, want map[string]struct{}) error {
	sess := key.Engine + ":" + key.NativeID
	if want == nil {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM result_assets WHERE session=? AND artifact=0 AND source=''`, sess)
		if err != nil {
			return err
		}
		want = map[string]struct{}{}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			want[id] = struct{}{}
		}
		if err = rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
	}
	if len(want) == 0 {
		return nil
	}
	evRows, err := tx.QueryContext(ctx, `SELECT `+eventColumns+` FROM events
		WHERE engine=? AND native_id=?
		AND (instr(text,'![')>0 OR instr(text,'Local image files, to read with the Read tool:')>0
			OR instr(output,'![')>0 OR instr(output,'Local image files, to read with the Read tool:')>0)
		ORDER BY seq`,
		key.Engine, key.NativeID)
	if err != nil {
		return err
	}
	var events []store.Event
	for evRows.Next() {
		_, ev, err := scanEvent(evRows)
		if err != nil {
			_ = evRows.Close()
			return err
		}
		events = append(events, ev)
	}
	if err = evRows.Err(); err != nil {
		_ = evRows.Close()
		return err
	}
	_ = evRows.Close()
	updates := map[string]string{}
	for _, ev := range events {
		ev.Event.Type = engine.NormalizeType(ev.Event.Type)
		_, imgs := engine.MessageParts(ev.Event.MediaText())
		if len(imgs) == 0 {
			continue
		}
		ident := NativeImageIdentity(ev.Offset, ev.Index, ev.Event)
		for i, img := range imgs {
			if img.Source == "" {
				continue
			}
			id := ImageOccurrence(ident, i)
			if _, ok := want[id]; ok {
				// Record only the raw source URL during legacy backfill so a
				// pre-upgrade CWD change cannot misattribute old cached bytes to
				// the current working directory.
				updates[id] = img.Source
			}
		}
	}
	for id, src := range updates {
		if _, err := tx.ExecContext(ctx, `UPDATE result_assets SET source=? WHERE session=? AND id=? AND source=''`, src, sess, id); err != nil {
			return err
		}
		delete(want, id)
	}
	return nil
}

// MirrorConversationImageAsset copies an already-ready, valid image asset's
// digest from a managed conversation row to its linked native upload row
// without touching the filesystem or re-decoding validated blobs.
func (s *Store) MirrorConversationImageAsset(ctx context.Context, fromSession, fromID, toSession, toID, turn string, ref store.Ref, queueUpload bool, expectedNativeGen int64) error {
	if fromSession == "" || fromID == "" || toSession == "" || toID == "" || fromSession == toSession {
		return nil
	}
	if expectedNativeGen >= 0 && ref.NativeID != "" {
		curGen, err := s.NativeSourceGeneration(ctx, ref)
		if err != nil {
			return err
		}
		if curGen != expectedNativeGen {
			return ErrConversationChanged
		}
	}
	var existing, existingSource string
	var existingValidated int
	if err := s.readDB.QueryRowContext(ctx, `SELECT a.digest, COALESCE(b.validated,0), a.source FROM result_assets a
		LEFT JOIN result_blobs b ON b.digest=a.digest WHERE a.session=? AND a.id=?`, toSession, toID).Scan(&existing, &existingValidated, &existingSource); err == nil && existing != "" && existingValidated >= turnresult.ImageValidationVersion {
		var fromDigest, fromSource string
		if s.readDB.QueryRowContext(ctx, `SELECT digest, source FROM result_assets WHERE session=? AND id=?`, fromSession, fromID).Scan(&fromDigest, &fromSource) == nil &&
			existing == fromDigest && (existingSource == fromSource || fromSource == "") {
			return nil
		}
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if expectedNativeGen >= 0 && ref.NativeID != "" {
			var curGen int64
			genErr := tx.QueryRowContext(ctx, `SELECT source_generation FROM sessions WHERE engine=? AND native_id=?`, ref.Engine, ref.NativeID).Scan(&curGen)
			if errors.Is(genErr, sql.ErrNoRows) || (genErr == nil && curGen != expectedNativeGen) {
				return ErrConversationChanged
			}
			if genErr != nil {
				return genErr
			}
		}
		var raw, digest, srcSource string
		var srcValidated int
		err := tx.QueryRowContext(ctx, `SELECT a.asset, a.digest, COALESCE(b.validated,0), a.source FROM result_assets a
			LEFT JOIN result_blobs b ON b.digest=a.digest WHERE a.session=? AND a.id=?`, fromSession, fromID).Scan(&raw, &digest, &srcValidated, &srcSource)
		if errors.Is(err, sql.ErrNoRows) || digest == "" {
			return nil
		}
		if err != nil {
			return err
		}
		var toPrev, toSource string
		var toValidated int
		toErr := tx.QueryRowContext(ctx, `SELECT a.digest, COALESCE(b.validated,0), a.source FROM result_assets a
			LEFT JOIN result_blobs b ON b.digest=a.digest WHERE a.session=? AND a.id=?`, toSession, toID).Scan(&toPrev, &toValidated, &toSource)
		if toErr != nil && !errors.Is(toErr, sql.ErrNoRows) {
			return toErr
		}
		mirrorAllowed, allowErr := mirrorAllowedForNativeTx(ctx, tx, ref, toSession, srcSource, toSource, toPrev)
		if allowErr != nil {
			return allowErr
		}
		if !mirrorAllowed {
			return nil
		}
		toReplace := toErr == nil && toPrev != "" && ((toSource != "" && srcSource != "" && toSource != srcSource) ||
			(toSource == "" && srcSource != "" && toPrev != digest))
		if toErr == nil && toPrev != "" && !toReplace {
			if toValidated >= turnresult.ImageValidationVersion {
				if toPrev == digest && toSource == "" && srcSource != "" {
					_, err := tx.ExecContext(ctx, `UPDATE result_assets SET source=? WHERE session=? AND id=? AND digest=? AND source=''`,
						srcSource, toSession, toID, digest)
					return err
				}
				return nil
			}
			var toData []byte
			if err := tx.QueryRowContext(ctx, `SELECT data FROM result_blobs WHERE digest=?`, toPrev).Scan(&toData); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if turnresult.Digest(toData) == toPrev && validImageBytes(toData) {
				if _, err := tx.ExecContext(ctx, `UPDATE result_blobs SET validated=MAX(validated, ?) WHERE digest=?`, turnresult.ImageValidationVersion, toPrev); err != nil {
					return err
				}
				if toPrev == digest && toSource == "" && srcSource != "" {
					_, err := tx.ExecContext(ctx, `UPDATE result_assets SET source=? WHERE session=? AND id=? AND digest=? AND source=''`,
						srcSource, toSession, toID, digest)
					return err
				}
				return nil
			}
			toReplace = true
		}
		if srcValidated < turnresult.ImageValidationVersion {
			var srcData []byte
			if err := tx.QueryRowContext(ctx, `SELECT data FROM result_blobs WHERE digest=?`, digest).Scan(&srcData); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if turnresult.Digest(srcData) != digest || !validImageBytes(srcData) {
				return nil
			}
			if _, err := tx.ExecContext(ctx, `UPDATE result_blobs SET validated=MAX(validated, ?) WHERE digest=?`, turnresult.ImageValidationVersion, digest); err != nil {
				return err
			}
		}
		var asset turnresult.Asset
		if err := json.Unmarshal([]byte(raw), &asset); err != nil {
			return err
		}
		asset.ID = toID
		toBody, err := json.Marshal(asset)
		if err != nil {
			return err
		}
		if toReplace {
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_assets(session,id,turn_id,artifact,asset,digest,source) VALUES(?1,?2,?3,0,?4,?5,?6)
				ON CONFLICT(session,id) DO UPDATE SET
				turn_id=CASE WHEN excluded.turn_id='' THEN result_assets.turn_id ELSE excluded.turn_id END,
				asset=CASE WHEN result_assets.digest='' OR result_assets.digest=?7 THEN excluded.asset ELSE result_assets.asset END,
				digest=CASE WHEN result_assets.digest='' OR result_assets.digest=?7 THEN excluded.digest ELSE result_assets.digest END,
				source=CASE WHEN result_assets.digest='' OR result_assets.digest=?7 THEN excluded.source ELSE result_assets.source END`,
				toSession, toID, turn, string(toBody), digest, srcSource, toPrev); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_assets(session,id,turn_id,artifact,asset,digest,source) VALUES(?1,?2,?3,0,?4,?5,?6)
				ON CONFLICT(session,id) DO UPDATE SET
				turn_id=CASE WHEN excluded.turn_id='' THEN result_assets.turn_id ELSE excluded.turn_id END,
				asset=CASE WHEN result_assets.digest='' THEN excluded.asset ELSE result_assets.asset END,
				digest=CASE WHEN result_assets.digest='' THEN excluded.digest ELSE result_assets.digest END,
				source=CASE WHEN result_assets.digest='' THEN excluded.source ELSE result_assets.source END`,
				toSession, toID, turn, string(toBody), digest, srcSource); err != nil {
				return err
			}
		}
		mirrorUpgraded := toErr == nil && (toPrev == "" || (toReplace && toPrev != digest))
		if mirrorUpgraded && turn != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES(?,?,'summary',?)
				ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=MAX(result_outbox.revision+1, excluded.revision)`,
				fromSession, turn, time.Now().UnixNano()); err != nil {
				return err
			}
		}
		if queueUpload && mirrorUpgraded {
			return queueUploadedImageHistoryTx(ctx, tx, fromSession, ref)
		}
		return nil
	})
}

// StoredNativeImageAsset looks up already-materialized image bytes stored
// under a linked managed conversation for the exact native event occurrence
// when the native upload key does not yet hold the ready blob (for example if
// the source file was deleted after local materialization). It checks that the
// linked conversation's source_generation matches the current native log
// generation and matches the exact event source hash, preventing stale reuse
// after native log replacement or filename reuse across turns.
func (s *Store) StoredNativeImageAsset(ctx context.Context, ref store.Ref, managedID, cwd, exactSource string, nativeImgs []engine.MessageImage, imageIndex int, occurrenceID, sourceURL string, requireSourceMatch bool, convCWD func(conv, runID string) string) (turnresult.Asset, []byte, string, bool, error) {
	if ref.NativeID == "" {
		return turnresult.Asset{}, nil, "", false, nil
	}
	nativeKey := ref.Engine + ":" + ref.NativeID
	rows, err := s.readDB.QueryContext(ctx, `SELECT cn.conversation
		FROM conversation_native cn
		JOIN sessions s ON s.engine=cn.engine AND s.native_id=cn.native_id
		WHERE cn.engine=? AND cn.native_id=? AND cn.source_generation=s.source_generation`,
		ref.Engine, ref.NativeID)
	if err != nil {
		return turnresult.Asset{}, nil, "", false, err
	}
	seen := map[string]struct{}{nativeKey: {}}
	var convs []string
	for rows.Next() {
		var conv string
		if err = rows.Scan(&conv); err != nil {
			_ = rows.Close()
			return turnresult.Asset{}, nil, "", false, err
		}
		if conv == "" {
			continue
		}
		if _, ok := seen[conv]; ok {
			continue
		}
		seen[conv] = struct{}{}
		convs = append(convs, conv)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return turnresult.Asset{}, nil, "", false, err
	}
	_ = rows.Close()

	effectiveSource := EffectiveImageSource(cwd, sourceURL)
	isRel := store.IsRelativeImageSource(sourceURL)
	loadValidated := func(conv, runID, id, wantSource string, allowEmptySource bool) (turnresult.Asset, []byte, string, bool, error) {
		_, asset, digest, validated, cachedSource, err := s.ResultAssetMeta(ctx, conv, id)
		if errors.Is(err, turnresult.ErrNotFound) || asset.Status != "ready" || digest == "" {
			return turnresult.Asset{}, nil, "", false, nil
		}
		if err != nil {
			return turnresult.Asset{}, nil, "", false, err
		}
		reusedSource := cachedSource
		if wantSource != "" {
			if cachedSource != "" && !CacheSourceMatches(cachedSource, wantSource, effectiveSource) {
				return turnresult.Asset{}, nil, "", false, nil
			}
			if isRel && cwd != "" && cachedSource != effectiveSource {
				// Unpinned legacy relative row from a linked managed run: only
				// reuse when the exact producing run (or an unambiguous
				// single-CWD conversation) matches cwd, and preserve the
				// unpinned source rather than fabricating a CWD-bound key.
				mcwd := ""
				if convCWD != nil {
					mcwd = convCWD(conv, runID)
				}
				if mcwd == "" || filepath.Clean(mcwd) != filepath.Clean(cwd) {
					return turnresult.Asset{}, nil, "", false, nil
				}
				if reusedSource == "" {
					reusedSource = wantSource
				}
			} else if cachedSource == "" && !allowEmptySource {
				return turnresult.Asset{}, nil, "", false, nil
			}
		}
		data, err := s.ResultBlob(ctx, digest)
		if err != nil || len(data) == 0 || turnresult.Digest(data) != digest {
			return turnresult.Asset{}, nil, "", false, nil
		}
		if !validated {
			if !validImageBytes(data) {
				return turnresult.Asset{}, nil, "", false, nil
			}
			_ = s.MarkResultBlobValidated(ctx, digest)
		}
		return asset, data, reusedSource, true, nil
	}

	for _, conv := range convs {
		if asset, data, src, ok, err := loadValidated(conv, "", occurrenceID, sourceURL, !requireSourceMatch); err != nil || ok {
			return asset, data, src, ok, err
		}
		if exactSource == "" || sourceURL == "" {
			continue
		}
		var ident, rawEvent string
		err := s.readDB.QueryRowContext(ctx, `SELECT s.identity, e.event FROM conversation_sources s
			JOIN conversation_events e ON e.conversation=s.conversation AND e.identity=s.identity
			WHERE s.conversation=? AND s.source=? AND e.event<>'' LIMIT 1`, conv, exactSource).Scan(&ident, &rawEvent)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return turnresult.Asset{}, nil, "", false, err
		}
		if err != nil {
			continue
		}
		runID := ""
		if rest, ok := strings.CutPrefix(ident, "w/"); ok {
			if id, _, ok := strings.Cut(rest, "/"); ok {
				runID = id
			}
		}
		var ev engine.Event
		if json.Unmarshal([]byte(rawEvent), &ev) != nil {
			continue
		}
		ev.Type = engine.NormalizeType(ev.Type)
		_, convImgs := engine.MessageParts(ev.MediaText())
		convIdx := -1
		if len(nativeImgs) > 0 {
			matched := MatchMessageImages(nativeImgs, convImgs)
			if imageIndex >= 0 && imageIndex < len(matched) {
				convIdx = matched[imageIndex]
			}
		} else if imageIndex >= 0 && imageIndex < len(convImgs) && convImgs[imageIndex].Source == sourceURL {
			convIdx = imageIndex
		}
		if convIdx < 0 || convIdx >= len(convImgs) || convImgs[convIdx].Source != sourceURL {
			continue
		}
		partIdx := convImgs[convIdx].Part
		if partIdx < 0 || partIdx >= len(ev.Parts) {
			continue
		}
		attID := ev.Parts[partIdx].AttachmentID
		if attID == "" {
			continue
		}
		if asset, data, src, ok, err := loadValidated(conv, runID, attID, sourceURL, true); err != nil || ok {
			return asset, data, src, ok, err
		}
	}
	return turnresult.Asset{}, nil, "", false, nil
}

func queueUploadedImageHistoryTx(ctx context.Context, tx *sql.Tx, session string, ref store.Ref) error {
	var keys []string
	if ref.NativeID != "" {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions WHERE engine=? AND native_id=? AND excluded=0 AND owner='')`,
			ref.Engine, ref.NativeID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			keys = append(keys, ref.Engine+":"+ref.NativeID)
		}
	} else {
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT s.engine||':'||s.native_id FROM sessions s
			WHERE s.excluded=0 AND s.owner=''
			AND (s.engine||':'||s.native_id=?1
				OR (s.managed_id<>'' AND s.managed_id=?1)
				OR EXISTS(SELECT 1 FROM conversation_native cn WHERE cn.engine=s.engine AND cn.native_id=s.native_id AND cn.conversation=?1))`, session)
		if err != nil {
			return err
		}
		for rows.Next() {
			var k string
			if err = rows.Scan(&k); err != nil {
				_ = rows.Close()
				return err
			}
			keys = append(keys, k)
		}
		if err = rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
	}
	for _, key := range keys {
		if err := bumpImageHistoryTx(ctx, tx, key); err != nil {
			return err
		}
	}
	return nil
}

func bumpImageHistoryTx(ctx context.Context, tx *sql.Tx, key string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES(?,'','image-history-gen',1)
		ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=result_outbox.revision+1`, key); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES(?,'','image-history',0)
		ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=0`, key)
	return err
}

func (s *Store) ResultAsset(ctx context.Context, session, id string, withData bool) (string, turnresult.Asset, []byte, error) {
	var turn string
	var asset turnresult.Asset
	var body string
	var data []byte
	var err error
	if withData {
		err = s.readDB.QueryRowContext(ctx, `SELECT a.turn_id,a.asset,b.data FROM result_assets a LEFT JOIN result_blobs b ON b.digest=a.digest
		WHERE a.session=? AND a.id=?`, session, id).Scan(&turn, &body, &data)
	} else {
		err = s.readDB.QueryRowContext(ctx, `SELECT turn_id,asset FROM result_assets WHERE session=? AND id=?`, session, id).Scan(&turn, &body)
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = turnresult.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(body), &asset)
	}
	return turn, asset, data, err
}

func (s *Store) ResultArtifacts(ctx context.Context, session, turn string) ([]turnresult.Asset, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT asset FROM result_assets WHERE session=? AND turn_id=? AND artifact=1 ORDER BY id LIMIT ?`,
		session, turn, turnresult.MaxAssets)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []turnresult.Asset
	for rows.Next() {
		var raw string
		var item turnresult.Asset
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) RevokeResultArtifact(ctx context.Context, session, turn, id string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var digest string
		err := tx.QueryRowContext(ctx, `DELETE FROM result_assets WHERE session=? AND turn_id=? AND id=? AND artifact=1 RETURNING digest`,
			session, turn, id).Scan(&digest)
		if errors.Is(err, sql.ErrNoRows) {
			return turnresult.ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM result_blobs WHERE digest=? AND NOT EXISTS(SELECT 1 FROM result_assets WHERE digest=?)`, digest, digest)
		return err
	})
}

// Match the partial conversation_events_turn index, skipping tombstones.
// CROSS JOIN keeps json_each before the asset lookup so SQLite can seek by
// (session, id) instead of scanning every asset for each event in the turn.
const resultTurnImagesFrom = `FROM conversation_events e JOIN json_each(NULLIF(e.event,''),'$.parts') p
		CROSS JOIN result_assets a ON a.session=e.conversation AND a.id=json_extract(p.value,'$.attachment_id')
		WHERE e.conversation=? AND e.event <> '' AND json_extract(e.event,'$.turn_id')=?`

// HasResultTurnImage checks an occurrence against the same journal as the
// summary. Native assets can be collected before a history turn ID exists.
func (s *Store) HasResultTurnImage(ctx context.Context, session, turn, id string) (bool, error) {
	var exists bool
	err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 `+resultTurnImagesFrom+` AND a.id=?)`,
		session, turn, id).Scan(&exists)
	return exists, err
}

// ResultTurnImages returns occurrence IDs in message order. The JSON event
// journal is the authority for ordering and turn association after reconciliation.
func (s *Store) ResultTurnImages(ctx context.Context, session, turn string) ([]turnresult.Asset, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT DISTINCT a.asset, e.seq, CAST(p.key AS INTEGER)
		`+resultTurnImagesFrom+` ORDER BY e.seq,CAST(p.key AS INTEGER) LIMIT ?`,
		session, turn, turnresult.MaxAssets)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []turnresult.Asset
	for rows.Next() {
		var raw string
		var cursor, part int64
		var item turnresult.Asset
		if err = rows.Scan(&raw, &cursor, &part); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) HasResultTurn(ctx context.Context, session, turn string) (bool, error) {
	var exists bool
	err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_events WHERE conversation=? AND event <> '' AND json_extract(event,'$.turn_id')=?)`,
		session, turn).Scan(&exists)
	return exists, err
}

// ResultUpload records a changed turn summary for the next synchronization pass.
func (s *Store) QueueResultSummary(ctx context.Context, session, turn string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES(?,?,'summary',?) ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=MAX(result_outbox.revision+1, excluded.revision)`, session, turn, time.Now().UnixNano())
	return err
}

type ResultPending struct {
	Session, Turn string
	Stamp         int64
}

func (s *Store) PendingResultSummaries(ctx context.Context) ([]ResultPending, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT session,turn_id,revision FROM result_outbox WHERE kind='summary' ORDER BY revision,session,turn_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ResultPending
	for rows.Next() {
		var item ResultPending
		if err = rows.Scan(&item.Session, &item.Turn, &item.Stamp); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) ResultSummaryUploaded(ctx context.Context, item ResultPending) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM result_outbox WHERE session=? AND turn_id=? AND kind='summary' AND revision=?`, item.Session, item.Turn, item.Stamp)
	return err
}

// TurnSummaryImagesSignature computes a deterministic non-zero 63-bit
// fingerprint of the ordered turn summary images slice (ID, status, version).
// Storing it in result_outbox.revision for kind='summary-missing' lets
// background recovery detect attachment-ID or status changes even when the
// normalized path and missing count stay identical or across daemon restarts.
func TurnSummaryImagesSignature(images []turnresult.Asset) int64 {
	h := fnv.New64a()
	var lenBuf [8]byte
	writeStr := func(s string) {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(s)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(s))
	}
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(images)))
	_, _ = h.Write(lenBuf[:])
	for _, img := range images {
		writeStr(img.ID)
		writeStr(img.Status)
		writeStr(img.Version)
	}
	sig := int64(h.Sum64() & 0x7fffffffffffffff)
	if sig == 0 {
		sig = 1
	}
	return sig
}

// MarkResultSummaryMissingImages records or clears whether an uploaded turn
// summary still contains missing images so workspace policy changes and late
// file/reference changes can automatically re-queue summaries (even without a
// native session). imageSig stores the uploaded summary's TurnSummaryImagesSignature
// in revision (or 0 when unknown).
func (s *Store) MarkResultSummaryMissingImages(ctx context.Context, session, turn string, hasMissing bool, imageSig int64) error {
	if session == "" || turn == "" {
		return nil
	}
	if hasMissing {
		_, err := s.db.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES(?,?,'summary-missing',?)
			ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=excluded.revision`, session, turn, imageSig)
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM result_outbox WHERE session=? AND turn_id=? AND kind='summary-missing'`, session, turn)
	return err
}

// MissingImageSummaries lists uploaded turn summaries that still contain
// missing images so background pushes can re-queue them when late files arrive.
func (s *Store) MissingImageSummaries(ctx context.Context) ([]ResultPending, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT session,turn_id,revision FROM result_outbox WHERE kind='summary-missing' ORDER BY session,turn_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ResultPending
	for rows.Next() {
		var item ResultPending
		if err = rows.Scan(&item.Session, &item.Turn, &item.Stamp); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ResultTurnMissingState inspects the turn's active conversation_events rows
// using the exact same ordering and MaxAssets cap as ResultTurnImages, returning
// the distinct recorded source keys of active missing image assets, the count
// of active missing image assets, the TurnSummaryImagesSignature of the capped
// image list, and whether the turn exists in conversation_events.
func (s *Store) ResultTurnMissingState(ctx context.Context, session, turn string) (sources []string, missingCount int, imageSig int64, hasEvents bool, err error) {
	hasEvents, err = s.HasResultTurn(ctx, session, turn)
	if err != nil || !hasEvents {
		return nil, 0, 0, hasEvents, err
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT DISTINCT a.asset, a.digest, a.source, e.seq, CAST(p.key AS INTEGER)
		`+resultTurnImagesFrom+`
		ORDER BY e.seq, CAST(p.key AS INTEGER) LIMIT ?`,
		session, turn, turnresult.MaxAssets)
	if err != nil {
		return nil, 0, 0, true, err
	}
	defer rows.Close()
	var images []turnresult.Asset
	seen := map[string]struct{}{}
	for rows.Next() {
		var raw, digest, src string
		var seq, part int64
		var item turnresult.Asset
		if err = rows.Scan(&raw, &digest, &src, &seq, &part); err != nil {
			return nil, 0, 0, true, err
		}
		if err = json.Unmarshal([]byte(raw), &item); err != nil {
			return nil, 0, 0, true, err
		}
		images = append(images, item)
		if digest == "" || item.Status != "ready" {
			missingCount++
			if src != "" {
				if _, ok := seen[src]; !ok {
					seen[src] = struct{}{}
					sources = append(sources, src)
				}
			}
		}
	}
	if err = rows.Err(); err != nil {
		return nil, 0, 0, true, err
	}
	return sources, missingCount, TurnSummaryImagesSignature(images), true, nil
}

// ConversationNativeRef returns the linked native ref recorded for a
// conversation ID, if any, so surviving resumed runs can still be resolved
// after the original root managed run directory has been deleted.
func (s *Store) ConversationNativeRef(ctx context.Context, conversation string) (store.Ref, bool, error) {
	if conversation == "" {
		return store.Ref{}, false, nil
	}
	var ref store.Ref
	err := s.readDB.QueryRowContext(ctx, `SELECT engine, native_id FROM conversation_roots WHERE conversation = ? LIMIT 1`, conversation).Scan(&ref.Engine, &ref.NativeID)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.readDB.QueryRowContext(ctx, `SELECT engine, native_id FROM conversation_native WHERE conversation = ? LIMIT 1`, conversation).Scan(&ref.Engine, &ref.NativeID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = s.readDB.QueryRowContext(ctx, `SELECT engine, native_id FROM sessions WHERE managed_id = ? AND native_id <> '' LIMIT 1`, conversation).Scan(&ref.Engine, &ref.NativeID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		var uploadRef string
		err = s.readDB.QueryRowContext(ctx, `SELECT upload_ref FROM turn_completions WHERE source = '' AND session = ? AND upload_ref <> '' ORDER BY seq DESC LIMIT 1`, conversation).Scan(&uploadRef)
		if errors.Is(err, sql.ErrNoRows) {
			return store.Ref{}, false, nil
		}
		if err == nil {
			if parsed, perr := store.ParseRef(uploadRef); perr == nil && parsed.Engine != "" && parsed.NativeID != "" {
				if _, managedOnly := parsed.ManagedCompletionID(); !managedOnly {
					return parsed, true, nil
				}
			}
			return store.Ref{}, false, nil
		}
	}
	if err != nil {
		return store.Ref{}, false, err
	}
	ref.Machine = s.machine
	return ref, ref.Engine != "" && ref.NativeID != "", nil
}

// ConversationAliasesForRef lists prior conversation keys linked to ref so
// reads via engine:native_id after a deleted root run can still locate cached
// assets whose original disk files were already removed.
func (s *Store) ConversationAliasesForRef(ctx context.Context, ref store.Ref) ([]string, error) {
	if ref.Engine == "" || ref.NativeID == "" {
		return nil, nil
	}
	nativeKey := ref.Engine + ":" + ref.NativeID
	uploadRef := store.Ref{Machine: s.machine, Engine: ref.Engine, NativeID: ref.NativeID}.String()
	rows, err := s.readDB.QueryContext(ctx, `SELECT DISTINCT conv FROM (
		SELECT conversation AS conv FROM conversation_roots WHERE engine = ?1 AND native_id = ?2
		UNION
		SELECT conversation AS conv FROM conversation_native WHERE engine = ?1 AND native_id = ?2
		UNION
		SELECT managed_id AS conv FROM sessions WHERE engine = ?1 AND native_id = ?2 AND managed_id <> ''
		UNION
		SELECT session AS conv FROM turn_completions WHERE source = '' AND upload_ref <> '' AND (upload_ref = ?3 OR upload_ref = machine || ':' || ?4)
	) WHERE conv <> ''`, ref.Engine, ref.NativeID, uploadRef, nativeKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var conv string
		if err = rows.Scan(&conv); err != nil {
			return nil, err
		}
		out = append(out, conv)
	}
	return out, rows.Err()
}

// HasConversationImage reports whether attachmentID appears in any live
// conversation_events part for session.
func (s *Store) HasConversationImage(ctx context.Context, session, attachmentID string) (bool, error) {
	var exists bool
	err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM conversation_events e, json_each(NULLIF(e.event,''),'$.parts') p
		WHERE e.conversation=? AND json_extract(p.value,'$.attachment_id')=?
	)`, session, attachmentID).Scan(&exists)
	return exists, err
}

// BackfillResultSummaries schedules previously completed managed turns when
// upgrading an existing collector. The marker and queued work are atomic.
func (s *Store) BackfillResultSummaries(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var done bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_outbox WHERE kind='migration')`).Scan(&done); err != nil || done {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision)
			SELECT session,turn_id,'summary',finished FROM turn_completions WHERE source='' AND upload_ref<>''
			ON CONFLICT DO NOTHING`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES('','','migration',0) ON CONFLICT DO NOTHING`)
		return err
	})
}

// MediaLinks resolves file positions that unified reconciliation already
// matched. It never adds a guessed managed turn to a native-only event.
func (s *Store) MediaLinks(ctx context.Context, ref store.Ref, first, last int64) (map[[2]int64]store.CompletionLink, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT e.file_offset,e.idx,l.turn_id,l.turn FROM events e
		JOIN completion_event_links l ON l.seq=e.seq
		WHERE e.engine=? AND e.native_id=? AND e.file_offset BETWEEN ? AND ?`, ref.Engine, ref.NativeID, first, last)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[2]int64]store.CompletionLink{}
	for rows.Next() {
		var l store.CompletionLink
		if err = rows.Scan(&l.Offset, &l.Index, &l.TurnID, &l.Turn); err != nil {
			return nil, err
		}
		out[[2]int64{l.Offset, int64(l.Index)}] = l
	}
	return out, rows.Err()
}

// BackfillResultImages queues only previously uploaded sessions whose stored
// events already have an image marker. Existing transcript cursors stay intact.
func (s *Store) BackfillResultImages(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var done, doneToolNote bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_outbox WHERE kind='image-migration')`).Scan(&done); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_outbox WHERE kind='image-migration-tool-note')`).Scan(&doneToolNote); err != nil {
			return err
		}
		if done && doneToolNote {
			return nil
		}
		if !done {
			_, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision)
				SELECT s.engine||':'||s.native_id,'','image-history',0 FROM sessions s
				WHERE s.excluded=0 AND s.owner='' AND s.cwd<>'' AND s.uploaded_seq>0 AND EXISTS (
					SELECT 1 FROM events e WHERE e.engine=s.engine AND e.native_id=s.native_id AND e.seq<=s.uploaded_seq
					AND (instr(e.text,'![')>0 OR instr(e.text,'Local image files, to read with the Read tool:')>0
						OR instr(e.output,'![')>0 OR instr(e.output,'Local image files, to read with the Read tool:')>0
						OR instr(e.text,'[图片无法读取]')>0 OR instr(e.text,'[图片未提供可读取的地址]')>0))
				ON CONFLICT DO NOTHING`)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES('','','image-migration',0) ON CONFLICT DO NOTHING`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES('','','image-migration-tool-note',0) ON CONFLICT DO NOTHING`); err != nil {
				return err
			}
			return nil
		}
		// Upgraded DBs that ran an older image-migration before tool output
		// "Local image files, to read with the Read tool:" notes were matched:
		// perform a one-time scan for uploaded sessions referencing images in
		// tool output so sessions without prior result_assets are still queued.
		rows, err := tx.QueryContext(ctx, `SELECT s.engine||':'||s.native_id FROM sessions s
			WHERE s.excluded=0 AND s.owner='' AND s.cwd<>'' AND s.uploaded_seq>0 AND EXISTS (
				SELECT 1 FROM events e WHERE e.engine=s.engine AND e.native_id=s.native_id AND e.seq<=s.uploaded_seq
				AND instr(e.output,'Local image files, to read with the Read tool:')>0)`)
		if err != nil {
			return err
		}
		var keys []string
		for rows.Next() {
			var k string
			if err = rows.Scan(&k); err != nil {
				_ = rows.Close()
				return err
			}
			keys = append(keys, k)
		}
		if err = rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		for _, k := range keys {
			if err := bumpImageHistoryTx(ctx, tx, k); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES('','','image-migration-tool-note',0) ON CONFLICT DO NOTHING`)
		return err
	})
}

// Missing, excluded and transferred sessions must remain selectable for cleanup.
// Build the set of unuploaded sessions once per query, not once per queued image.
const eligibleImageHistory = `o.kind='image-history' AND o.session NOT IN (
	SELECT engine||':'||native_id FROM sessions
	WHERE excluded=0 AND owner='' AND uploaded_seq<=0
)`

func (s *Store) ResultImageBackfill(ctx context.Context) (store.Ref, int64, int64, bool, error) {
	var ref store.Ref
	var key string
	var cursor, gen int64
	err := s.readDB.QueryRowContext(ctx, `SELECT o.session,o.revision,
		COALESCE((SELECT g.revision FROM result_outbox g WHERE g.session=o.session AND g.turn_id='' AND g.kind='image-history-gen'),0)
		FROM result_outbox o
		WHERE `+eligibleImageHistory+`
		ORDER BY o.revision,o.session LIMIT 1`).Scan(&key, &cursor, &gen)
	if errors.Is(err, sql.ErrNoRows) {
		return ref, 0, 0, false, nil
	}
	if err != nil {
		return ref, 0, 0, false, err
	}
	ref, err = store.ParseLocalRef(key)
	return ref, cursor, gen, err == nil, err
}

func (s *Store) ResultImageBackfillGen(ctx context.Context, ref store.Ref) (int64, error) {
	if ref.NativeID == "" {
		return 0, nil
	}
	key := ref.Engine + ":" + ref.NativeID
	var gen int64
	err := s.readDB.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM result_outbox WHERE session=? AND turn_id='' AND kind='image-history-gen'),0)`, key).Scan(&gen)
	return gen, err
}

func (s *Store) BumpResultImageBackfill(ctx context.Context, ref store.Ref) error {
	if ref.NativeID == "" {
		return nil
	}
	key := ref.Engine + ":" + ref.NativeID
	return s.tx(ctx, func(tx *sql.Tx) error {
		return bumpImageHistoryTx(ctx, tx, key)
	})
}

func (s *Store) ResultImageHistory(ctx context.Context, ref store.Ref, after int64) ([]store.Event, int64, error) {
	events, next, _, _, err := s.ResultImageHistoryWithGen(ctx, ref, after)
	return events, next, err
}

func (s *Store) ResultImageHistoryWithGen(ctx context.Context, ref store.Ref, after int64) ([]store.Event, int64, int64, string, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT
		COALESCE((SELECT s.source_generation FROM sessions s WHERE s.engine=e.engine AND s.native_id=e.native_id), 0),
		COALESCE((SELECT s.cwd FROM sessions s WHERE s.engine=e.engine AND s.native_id=e.native_id), ''), `+eventColumns+` FROM events e
		WHERE e.engine=? AND e.native_id=? AND e.seq>? AND e.seq<=(SELECT uploaded_seq FROM sessions s WHERE s.engine=e.engine AND s.native_id=e.native_id)
		AND (instr(e.text,'![')>0 OR instr(e.text,'Local image files, to read with the Read tool:')>0
			OR instr(e.output,'![')>0 OR instr(e.output,'Local image files, to read with the Read tool:')>0
			OR instr(e.text,'[图片无法读取]')>0 OR instr(e.text,'[图片未提供可读取的地址]')>0)
		ORDER BY e.seq LIMIT 24`, ref.Engine, ref.NativeID, after)
	if err != nil {
		return nil, after, 0, "", err
	}
	defer rows.Close()
	var events []store.Event
	var srcGen int64
	var cwd string
	for rows.Next() {
		var gen int64
		var rowCWD string
		seq, event, err := scanEventRow(rows, &gen, &rowCWD)
		if err != nil {
			return nil, after, 0, "", err
		}
		srcGen, cwd = gen, rowCWD
		after = seq
		events = append(events, event)
	}
	return events, after, srcGen, cwd, rows.Err()
}

func (s *Store) AdvanceResultImageBackfill(ctx context.Context, ref store.Ref, cursor, gen int64, done bool) error {
	key := ref.Engine + ":" + ref.NativeID
	return s.tx(ctx, func(tx *sql.Tx) error {
		var currentGen int64
		err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM result_outbox WHERE session=? AND turn_id='' AND kind='image-history-gen'),0)`, key).Scan(&currentGen)
		if err != nil {
			return err
		}
		if currentGen != gen {
			// A newer backfill generation was enqueued concurrently while this
			// batch was uploading; keep the newer job intact from its cursor.
			return nil
		}
		if done {
			_, err = tx.ExecContext(ctx, `DELETE FROM result_outbox WHERE session=? AND kind='image-history'`, key)
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE result_outbox SET revision=? WHERE session=? AND kind='image-history'`, cursor, key)
		return err
	})
}

// SyncWorkspaceImageBackfill queues already-uploaded sessions and managed
// turns that still hold missing image assets whenever the daemon's allowed
// workspace image policy changes. On the one-time daemon upgrade pass
// (image-recovery-v2), validation version upgrades (image-validation-ver), and
// once a remote gateway advertises corrupt image repair support
// (image-repair-pending -> image-repair-v1 finalized only after all queued
// repair uploads succeed on repair-capable replicas), it also reconciles
// sessions and turn summaries whose local assets are already ready.
func (s *Store) SyncWorkspaceImageBackfill(ctx context.Context, fingerprint string, remoteCanRepair bool) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var hasRecoveryV2 bool
		var valVer, repairVer, repairPendingVer int64
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_outbox WHERE session='' AND turn_id='' AND kind='image-recovery-v2')`).Scan(&hasRecoveryV2); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM result_outbox WHERE session='' AND turn_id='' AND kind='image-validation-ver'),0)`).Scan(&valVer); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM result_outbox WHERE session='' AND turn_id='' AND kind='image-repair-v1'),0)`).Scan(&repairVer); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM result_outbox WHERE session='' AND turn_id='' AND kind='image-repair-pending'),0)`).Scan(&repairPendingVer); err != nil {
			return err
		}
		var prev string
		err := tx.QueryRowContext(ctx, `SELECT turn_id FROM result_outbox WHERE session='' AND kind='image-workspace-sync' LIMIT 1`).Scan(&prev)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		needValidation := valVer < turnresult.ImageValidationVersion
		needRepairStart := remoteCanRepair && repairVer < turnresult.ImageValidationVersion && repairPendingVer < turnresult.ImageValidationVersion
		needFullRecovery := !hasRecoveryV2 || needValidation || needRepairStart
		needPolicySync := err != nil || prev != fingerprint
		if !needFullRecovery && !needPolicySync {
			return nil
		}
		if !hasRecoveryV2 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES('','','image-recovery-v2',0) ON CONFLICT DO NOTHING`); err != nil {
				return err
			}
		}
		if needValidation {
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES('','','image-validation-ver',?)
				ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=MAX(result_outbox.revision, excluded.revision)`,
				turnresult.ImageValidationVersion); err != nil {
				return err
			}
		}
		if needRepairStart {
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES('','','image-repair-pending',?)
				ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=MAX(result_outbox.revision, excluded.revision)`,
				turnresult.ImageValidationVersion); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM result_outbox WHERE session='' AND kind='image-workspace-sync'`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES('',?,'image-workspace-sync',0)`, fingerprint); err != nil {
			return err
		}
		// Expand aliases once. Correlated lookups per (session, asset) pair
		// can monopolize the only writer for the entire startup backfill.
		sessionQuery := `WITH eligible AS (
			SELECT engine, native_id, engine||':'||native_id AS ref, managed_id
			FROM sessions WHERE excluded=0 AND owner='' AND uploaded_seq>0
		), aliases(ref, asset_session) AS (
			SELECT ref, ref FROM eligible
			UNION ALL SELECT ref, managed_id FROM eligible WHERE managed_id<>''
			UNION ALL SELECT e.ref, cn.conversation FROM eligible e
				JOIN conversation_native cn USING(engine,native_id)
		)
		SELECT DISTINCT x.ref FROM aliases x
		JOIN result_assets a ON a.session=x.asset_session
		WHERE a.artifact=0`
		if !needFullRecovery {
			sessionQuery += ` AND a.digest=''`
		}
		rows, err := tx.QueryContext(ctx, sessionQuery)
		if err != nil {
			return err
		}
		var keys []string
		for rows.Next() {
			var k string
			if err = rows.Scan(&k); err != nil {
				_ = rows.Close()
				return err
			}
			keys = append(keys, k)
		}
		if err = rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		for _, key := range keys {
			if err := bumpImageHistoryTx(ctx, tx, key); err != nil {
				return err
			}
		}
		now := time.Now().UnixNano()
		summaryQuery := `WITH aliases(session, asset_session) AS (
			SELECT DISTINCT session, session FROM turn_completions WHERE source='' AND upload_ref<>''
			UNION ALL SELECT conversation, engine||':'||native_id FROM conversation_native
			UNION ALL SELECT managed_id, engine||':'||native_id FROM sessions WHERE managed_id<>''
			UNION ALL SELECT engine||':'||native_id, managed_id FROM sessions WHERE managed_id<>''
		)
		INSERT INTO result_outbox(session,turn_id,kind,revision)
			SELECT DISTINCT c.session, c.turn_id, 'summary', ?
			FROM aliases x
			JOIN turn_completions c ON c.session=x.session
			JOIN result_assets a ON a.session=x.asset_session
			WHERE c.source='' AND c.upload_ref<>'' AND a.artifact=0
			AND (a.turn_id='' OR a.turn_id=c.turn_id)`
		if !needFullRecovery {
			summaryQuery += ` AND a.digest=''`
		}
		summaryQuery += ` ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=MAX(result_outbox.revision+1, excluded.revision)`
		if _, err := tx.ExecContext(ctx, summaryQuery, now); err != nil {
			return err
		}
		if needFullRecovery {
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision)
				SELECT DISTINCT a.session, a.turn_id, 'summary', ?
				FROM result_assets a
				WHERE a.artifact=0 AND a.turn_id<>''
				AND a.session NOT IN (
					SELECT engine||':'||native_id FROM sessions WHERE excluded<>0 OR owner<>'' OR uploaded_seq=0
					UNION ALL SELECT managed_id FROM sessions WHERE managed_id<>'' AND (excluded<>0 OR owner<>'' OR uploaded_seq=0)
				)
				ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=MAX(result_outbox.revision+1, excluded.revision)`, now); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision)
			SELECT DISTINCT session, turn_id, 'summary', ?
			FROM result_outbox
			WHERE kind='summary-missing' AND session<>'' AND turn_id<>''
			ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=MAX(result_outbox.revision+1, excluded.revision)`, now); err != nil {
			return err
		}
		return nil
	})
}

// ImageRepairPending reports whether a historical image repair pass is still
// awaiting confirmation from repair-capable gateway replicas.
func (s *Store) ImageRepairPending(ctx context.Context) (bool, error) {
	var pending bool
	err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_outbox WHERE session='' AND turn_id='' AND kind='image-repair-pending' AND revision>=?)`,
		turnresult.ImageValidationVersion).Scan(&pending)
	return pending, err
}

// TryCompleteImageRepair finalizes the one-time image-repair-v1 marker only
// once every queued image-history and turn summary job has drained without
// hitting an old non-repair-capable gateway replica.
func (s *Store) TryCompleteImageRepair(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var pendingVer int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM result_outbox WHERE session='' AND turn_id='' AND kind='image-repair-pending'),0)`).Scan(&pendingVer); err != nil || pendingVer == 0 {
			return err
		}
		var hasOutbox, hasPendingSessions, hasHistory, hasSummary bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM outbox WHERE kind='delete')`).Scan(&hasOutbox); err != nil || hasOutbox {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM sessions s
			WHERE s.excluded=0 AND s.owner='' AND s.cwd<>''
			AND (s.row_dirty<>0 OR s.uploaded_seq < COALESCE((SELECT MAX(seq) FROM events e WHERE e.engine=s.engine AND e.native_id=s.native_id), 0))
		)`).Scan(&hasPendingSessions); err != nil || hasPendingSessions {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM result_outbox o
			WHERE `+eligibleImageHistory+`
		)`).Scan(&hasHistory); err != nil || hasHistory {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_outbox WHERE kind='summary')`).Scan(&hasSummary); err != nil || hasSummary {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM result_outbox WHERE session='' AND turn_id='' AND kind='image-repair-pending'`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES('','','image-repair-v1',?)
			ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=MAX(result_outbox.revision, excluded.revision)`, pendingVer)
		return err
	})
}
