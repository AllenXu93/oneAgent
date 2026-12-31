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
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnreview"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

var cachedImageName = regexp.MustCompile(`^[a-f0-9]{64}\.(png|jpg|gif|webp|bmp)$`)

// resultImagePolicy defines which local directories materializeImages may read
// image files from: the private attachment cache, the session's cwd (which also
// resolves relative Markdown links), and registered workspace directories.
type resultImagePolicy struct {
	cwd         string
	stateDir    string
	excludeDirs []string
	rootsLoaded bool
	roots       []string
}

func newResultImagePolicy(cwd, stateDir string, cfg config.Config) *resultImagePolicy {
	return &resultImagePolicy{
		cwd:         cwd,
		stateDir:    stateDir,
		excludeDirs: cfg.Collect.ExcludeDirs,
	}
}

func (p *resultImagePolicy) workspaceRoots() []string {
	if p == nil {
		return nil
	}
	if !p.rootsLoaded {
		p.roots = workspaceImageRoots(p.stateDir)
		p.rootsLoaded = true
	}
	return p.roots
}

func workspaceImageRoots(stateDir string) []string {
	if stateDir == "" {
		return nil
	}
	reg, err := workspace.Open(stateDir)
	if err != nil {
		return nil
	}
	var roots []string
	seen := map[string]struct{}{}
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || !filepath.IsAbs(dir) {
			return
		}
		dir = filepath.Clean(dir)
		if dir == string(filepath.Separator) {
			return
		}
		if real, err := filepath.EvalSymlinks(dir); err == nil && real == string(filepath.Separator) {
			return
		}
		if _, ok := seen[dir]; ok {
			return
		}
		seen[dir] = struct{}{}
		roots = append(roots, dir)
	}
	for _, w := range reg.List() {
		for _, d := range w.Directories() {
			add(d.Path)
			add(d.Repo)
		}
	}
	return roots
}

func workspacePolicyFingerprint(stateDir string, cfg config.Config) string {
	roots := slices.Clone(workspaceImageRoots(stateDir))
	slices.Sort(roots)
	excludes := make([]string, 0, len(cfg.Collect.ExcludeDirs))
	for _, dir := range cfg.Collect.ExcludeDirs {
		if dir = strings.TrimSpace(dir); dir != "" {
			excludes = append(excludes, filepath.Clean(dir))
		}
	}
	slices.Sort(excludes)
	var b strings.Builder
	b.WriteString("v1\x00roots\x00")
	for _, r := range roots {
		b.WriteString(r)
		b.WriteByte(0)
	}
	b.WriteString("exclude\x00")
	for _, e := range excludes {
		b.WriteString(e)
		b.WriteByte(0)
	}
	return turnresult.Digest([]byte(b.String()))
}

func workspaceStamp(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	info, err := os.Stat(filepath.Join(stateDir, workspace.FileName))
	if err != nil {
		return "ws:none;"
	}
	var dev, ino uint64
	var ctime int64
	if _, ok := info.Sys().(*syscall.Stat_t); ok {
		id := nativeFileIdentity(info)
		dev, ino, ctime = id.Device, id.Inode, id.Change
	}
	return fmt.Sprintf("ws:%d/%d/%d/%d/%d;", dev, ino, info.Size(), info.ModTime().UnixNano(), ctime)
}

func pathMatchesExcludeDirs(p string, excludeDirs []string) bool {
	if len(excludeDirs) == 0 || p == "" {
		return false
	}
	cleanP := filepath.Clean(p)
	realP, realErr := filepath.EvalSymlinks(cleanP)
	var realDirP string
	if realErr != nil {
		if rd, err := filepath.EvalSymlinks(filepath.Dir(cleanP)); err == nil {
			realDirP = filepath.Join(rd, filepath.Base(cleanP))
		}
	}
	within := func(cand, dir string) bool {
		if cand == "" || dir == "" {
			return false
		}
		return cand == dir || strings.HasPrefix(cand, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
	}
	for _, raw := range excludeDirs {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		cleanDir := filepath.Clean(raw)
		realDir := cleanDir
		if r, err := filepath.EvalSymlinks(cleanDir); err == nil {
			realDir = r
		}
		if within(cleanP, cleanDir) || within(cleanP, realDir) {
			return true
		}
		if realErr == nil && (within(realP, cleanDir) || within(realP, realDir)) {
			return true
		}
		if realDirP != "" && (within(realDirP, cleanDir) || within(realDirP, realDir)) {
			return true
		}
	}
	return false
}

type missingFileProbe struct {
	path   string
	exists bool
	size   int64
	mtime  int64
	mode   os.FileMode
	dev    uint64
	ino    uint64
	ctime  int64
	uid    uint32
	gid    uint32
}

func probeMissingFile(path string) missingFileProbe {
	p := missingFileProbe{path: path}
	info, err := os.Stat(path)
	if err != nil {
		return p
	}
	p.exists = true
	p.size = info.Size()
	p.mtime = info.ModTime().UnixNano()
	p.mode = info.Mode()
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		id := nativeFileIdentity(info)
		p.dev = id.Device
		p.ino = id.Inode
		p.ctime = id.Change
		p.uid = st.Uid
		p.gid = st.Gid
	}
	return p
}

func missingProbesChanged(probes []missingFileProbe) bool {
	for _, want := range probes {
		if probeMissingFile(want.path) != want {
			return true
		}
	}
	return false
}

func evalExistingPrefix(path string) (string, bool) {
	cur := filepath.Clean(path)
	var tail []string
	for {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				real = filepath.Join(real, tail[i])
			}
			return real, true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func rawPathTraversesExclude(base, raw string, excludeDirs []string) bool {
	if len(excludeDirs) == 0 || raw == "" {
		return false
	}
	cur := base
	if filepath.IsAbs(raw) {
		cur = string(filepath.Separator)
	}
	if cur != "" && pathMatchesExcludeDirs(cur, excludeDirs) {
		return true
	}
	for _, seg := range strings.Split(filepath.ToSlash(raw), "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			cur = filepath.Dir(cur)
			continue
		}
		cur = filepath.Join(cur, seg)
		if pathMatchesExcludeDirs(cur, excludeDirs) {
			return true
		}
	}
	return false
}

func resultImageSource(policy *resultImagePolicy, source string) ([]byte, missingFileProbe, error) {
	u, err := url.Parse(source)
	if err != nil || source == "" || (u.Scheme != "" && (u.Scheme != "file" || u.Host != "")) || u.Host != "" {
		return nil, missingFileProbe{}, turnresult.ErrNotFound
	}
	path := u.Path
	if cache, err := engine.CachedImageDir(); err == nil {
		if filepath.Dir(path) == cache && cachedImageName.MatchString(filepath.Base(path)) {
			// Probe before reading so a file created or finished concurrently
			// after a failed read always differs on the next check.
			probe := probeMissingFile(path)
			data, err := readResultFile(cache, filepath.Base(path), turnresult.MaxImage)
			if err == nil && turnresult.Digest(data) == strings.SplitN(filepath.Base(path), ".", 2)[0] {
				return data, probe, nil
			}
			return nil, probe, turnresult.ErrNotFound
		}
	}
	if policy == nil {
		return nil, missingFileProbe{}, turnresult.ErrNotFound
	}
	if !filepath.IsAbs(path) {
		// Relative Markdown image links resolve only within the session's own cwd,
		// never against unrelated registered workspaces. Clean before both exclude
		// checks and os.OpenRoot so the checked path and opened path always match.
		if policy.cwd == "" || !filepath.IsLocal(path) {
			return nil, missingFileProbe{}, turnresult.ErrNotFound
		}
		if rawPathTraversesExclude(policy.cwd, path, policy.excludeDirs) {
			return nil, missingFileProbe{}, turnresult.ErrNotFound
		}
		cleanRel := filepath.Clean(path)
		if !filepath.IsLocal(cleanRel) {
			return nil, missingFileProbe{}, turnresult.ErrNotFound
		}
		full := filepath.Join(policy.cwd, cleanRel)
		probe := probeMissingFile(full)
		data, err, blocked := readResultFileChecked(policy.cwd, cleanRel, turnresult.MaxImage, full, policy.excludeDirs)
		if blocked {
			return nil, missingFileProbe{}, turnresult.ErrNotFound
		}
		return data, probe, err
	}
	if rawPathTraversesExclude("", path, policy.excludeDirs) {
		return nil, missingFileProbe{}, turnresult.ErrNotFound
	}
	var retryProbe missingFileProbe
	cleanCWD := ""
	if policy.cwd != "" {
		cleanCWD = filepath.Clean(policy.cwd)
		if data, probe, err, matched, blocked := readImageUnderRoot(cleanCWD, path, policy.excludeDirs); matched {
			if blocked {
				return nil, missingFileProbe{}, turnresult.ErrNotFound
			}
			if err == nil {
				return data, probe, nil
			}
			if retryProbe.path == "" && probe.path != "" {
				retryProbe = probe
			}
		}
	}
	for _, root := range policy.workspaceRoots() {
		if root == cleanCWD {
			continue
		}
		if data, probe, err, matched, blocked := readImageUnderRoot(root, path, policy.excludeDirs); matched {
			if blocked {
				return nil, missingFileProbe{}, turnresult.ErrNotFound
			}
			if err == nil {
				return data, probe, nil
			}
			if retryProbe.path == "" && probe.path != "" {
				retryProbe = probe
			}
		}
	}
	return nil, retryProbe, turnresult.ErrNotFound
}

func readImageUnderRoot(root, path string, excludeDirs []string) (data []byte, probe missingFileProbe, err error, matched bool, blocked bool) {
	root = filepath.Clean(root)
	if root == "" || !filepath.IsAbs(root) || root == string(filepath.Separator) {
		return nil, missingFileProbe{}, nil, false, false
	}
	realRoot, realRootErr := filepath.EvalSymlinks(root)
	if realRootErr == nil && realRoot == string(filepath.Separator) {
		return nil, missingFileProbe{}, nil, false, false
	}
	cleanPath := filepath.Clean(path)
	if rel, rerr := filepath.Rel(root, cleanPath); rerr == nil && filepath.IsLocal(rel) {
		probe = probeMissingFile(cleanPath)
		data, err, blocked = readResultFileChecked(root, rel, turnresult.MaxImage, cleanPath, excludeDirs)
		if blocked {
			return nil, missingFileProbe{}, err, true, true
		}
		return data, probe, err, true, false
	}
	// Handle canonicalized workspace roots when path traverses a host prefix
	// symlink (such as /var -> /private/var on macOS). Resolve only root and
	// path's parent directory so a leaf symlink outside allowed roots cannot
	// reach into a registered workspace. Keep probing the lexical cleanPath so
	// retargeting a directory symlink within the workspace invalidates cache.
	if realRootErr != nil {
		return nil, missingFileProbe{}, nil, false, false
	}
	realDir, derr := filepath.EvalSymlinks(filepath.Dir(cleanPath))
	if derr != nil {
		// Parent directory may not exist yet for a late-arriving image inside a
		// registered workspace (for example via /var -> /private/var on macOS).
		if resolved, ok := evalExistingPrefix(cleanPath); ok {
			if rel, rerr := filepath.Rel(realRoot, resolved); rerr == nil && filepath.IsLocal(rel) {
				if len(excludeDirs) > 0 && (pathMatchesExcludeDirs(cleanPath, excludeDirs) || pathMatchesExcludeDirs(resolved, excludeDirs)) {
					return nil, missingFileProbe{}, turnresult.ErrNotFound, true, true
				}
				return nil, probeMissingFile(cleanPath), os.ErrNotExist, true, false
			}
		}
		return nil, missingFileProbe{}, nil, false, false
	}
	candidate := filepath.Join(realDir, filepath.Base(cleanPath))
	rel, rerr := filepath.Rel(realRoot, candidate)
	if rerr != nil || !filepath.IsLocal(rel) {
		return nil, missingFileProbe{}, nil, false, false
	}
	probe = probeMissingFile(cleanPath)
	data, err, blocked = readResultFileChecked(realRoot, rel, turnresult.MaxImage, cleanPath, excludeDirs)
	if blocked {
		return nil, missingFileProbe{}, err, true, true
	}
	return data, probe, err, true, false
}

func readResultFileChecked(root, rel string, limit int64, refPath string, excludeDirs []string) ([]byte, error, bool) {
	rel = filepath.Clean(rel)
	if !filepath.IsLocal(rel) {
		return nil, turnresult.ErrNotFound, false
	}
	if len(excludeDirs) > 0 {
		if refPath != "" && pathMatchesExcludeDirs(refPath, excludeDirs) {
			return nil, turnresult.ErrNotFound, true
		}
		cur := root
		if pathMatchesExcludeDirs(cur, excludeDirs) {
			return nil, turnresult.ErrNotFound, true
		}
		if rel != "." {
			for _, seg := range strings.Split(rel, string(filepath.Separator)) {
				cur = filepath.Join(cur, seg)
				if pathMatchesExcludeDirs(cur, excludeDirs) {
					return nil, turnresult.ErrNotFound, true
				}
			}
		}
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err, false
	}
	defer dir.Close()
	info, err := dir.Stat(rel)
	if err != nil {
		return nil, err, false
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, turnresult.ErrInvalid, false
	}
	file, err := dir.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err, false
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, turnresult.ErrInvalid, false
	}
	if len(excludeDirs) > 0 {
		// Bind the exclusion check to the exact inode opened via os.OpenRoot.
		realTarget, rerr := filepath.EvalSymlinks(filepath.Join(root, rel))
		if rerr != nil {
			return nil, turnresult.ErrNotFound, true
		}
		targetInfo, serr := os.Stat(realTarget)
		if serr != nil || !os.SameFile(opened, targetInfo) || pathMatchesExcludeDirs(realTarget, excludeDirs) {
			return nil, turnresult.ErrNotFound, true
		}
	}
	data, err := turnresult.ReadBounded(file, limit)
	return data, err, false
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
	return local.ImageOccurrence(identity, index)
}

func nativeImageIdentity(offset int64, index int, e engine.Event) string {
	return local.NativeImageIdentity(offset, index, e)
}

func conversationImage(ctx context.Context, db *local.Store, ref store.Ref, cwd, source string) ([]byte, error) {
	data, _, err := resultImageSource(&resultImagePolicy{cwd: cwd, rootsLoaded: true}, source)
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

type imageMaterializeOptions struct {
	queueUpload            bool
	mirrorSession          string
	mirrorAssetIDs         []string
	guardNativeGen         bool
	nativeGen              int64
	rejectUnpinnedRelative bool
	storedFallback         func(imageIndex int, occurrenceID, sourceURL string, requireSourceMatch bool) (turnresult.Asset, []byte, string, bool, error)
}

func materializeImages(ctx context.Context, db *local.Store, key string, ref store.Ref, policy *resultImagePolicy, identity string, e *engine.Event, opts imageMaterializeOptions) ([]turnresult.Asset, []missingFileProbe, error) {
	parts, images := engine.MessageParts(e.MediaText())
	if len(parts) == 0 {
		return nil, nil, nil
	}
	expectedNativeGen := int64(-1)
	if opts.guardNativeGen {
		expectedNativeGen = opts.nativeGen
	}
	assets := make([]turnresult.Asset, 0, len(images))
	var retryProbes []missingFileProbe
	for i, image := range images {
		id := imageOccurrence(identity, i)
		mirrorID := ""
		if opts.mirrorSession != "" && opts.mirrorSession != key && i < len(opts.mirrorAssetIDs) {
			mirrorID = opts.mirrorAssetIDs[i]
		}
		part := &parts[image.Part]
		part.AttachmentID = id
		_, asset, digest, validated, cachedSource, err := db.ResultAssetMeta(ctx, key, id)
		if err != nil && !errors.Is(err, turnresult.ErrNotFound) {
			return nil, nil, err
		}
		inferredLegacySource := false
		if asset.Status == "ready" && cachedSource == "" {
			inferred, ierr := db.LegacyAssetSource(ctx, key, id)
			if ierr != nil {
				return nil, nil, ierr
			}
			if inferred != "" {
				cachedSource = inferred
				inferredLegacySource = true
			}
		}
		var data []byte
		var probe missingFileProbe
		replaceDigest := ""
		policyCWD := ""
		if policy != nil {
			policyCWD = policy.cwd
		}
		effectiveSource := local.EffectiveImageSource(policyCWD, image.Source)
		unpinnedLegacyRel := cachedSource != "" && store.IsRelativeImageSource(image.Source) && policyCWD != "" && cachedSource != effectiveSource
		sourceChanged := cachedSource != "" && image.Source != "" && (!local.CacheSourceMatches(cachedSource, image.Source, effectiveSource) || (opts.rejectUnpinnedRelative && unpinnedLegacyRel))
		upgradeSource := ""
		if !sourceChanged && inferredLegacySource {
			// Preserve unpinned legacy relative sources as raw relative paths so
			// historical screenshots are neither overwritten by later files at
			// the same path nor falsely bound to the current working directory.
			upgradeSource = cachedSource
		}
		if asset.Status == "ready" && !sourceChanged {
			if digest != "" && validated {
				if upgradeSource != "" {
					_ = db.SetResultAssetSource(ctx, key, id, digest, upgradeSource)
				}
				if mirrorID != "" {
					if err := db.MirrorConversationImageAsset(ctx, key, id, opts.mirrorSession, mirrorID, e.TurnID, ref, opts.queueUpload, expectedNativeGen); err != nil {
						return nil, nil, err
					}
				}
				part.Status = asset.Status
				assets = append(assets, asset)
				continue
			}
			// Unvalidated or older-version blob: load directly by immutable
			// digest so a concurrent repair can never cause an old corrupt
			// digest to be marked validated.
			if digest != "" {
				cachedData, derr := db.ResultBlob(ctx, digest)
				if derr != nil && !errors.Is(derr, turnresult.ErrNotFound) {
					return nil, nil, derr
				}
				if derr == nil && turnresult.Digest(cachedData) == digest {
					if _, validErr := turnresult.ImageType(cachedData); validErr == nil {
						_ = db.MarkResultBlobValidated(ctx, digest)
						if upgradeSource != "" {
							_ = db.SetResultAssetSource(ctx, key, id, digest, upgradeSource)
						}
						if mirrorID != "" {
							if err := db.MirrorConversationImageAsset(ctx, key, id, opts.mirrorSession, mirrorID, e.TurnID, ref, opts.queueUpload, expectedNativeGen); err != nil {
								return nil, nil, err
							}
						}
						part.Status = asset.Status
						assets = append(assets, asset)
						continue
					}
				}
			}
			// Cached blob failed strict image validation (for example a
			// half-written PNG or truncated progressive JPEG cached under
			// an older validator); re-read from disk or downgrade to
			// missing via CAS on replaceDigest so uploads do not get stuck
			// on HTTP 400 and concurrent repairs cannot be clobbered.
			replaceDigest = digest
			name := asset.Name
			if name == "" {
				name = fmt.Sprintf("图片 %d", i+1)
			}
			asset = turnresult.Asset{ID: id, Name: name, Status: "missing"}
		} else if asset.Status == "ready" && sourceChanged {
			// The message's image link changed while keeping the same
			// occurrence identity (for example a rewritten native log replacing
			// old.png with new.png); re-read the new source and replace via CAS.
			replaceDigest = digest
			name := asset.Name
			if name == "" {
				name = fmt.Sprintf("图片 %d", i+1)
			}
			asset = turnresult.Asset{ID: id, Name: name, Status: "missing"}
		}
		if asset.ID == "" {
			asset = turnresult.Asset{ID: id, Name: fmt.Sprintf("图片 %d", i+1), Status: "missing"}
		}
		storeSource := effectiveSource
		if len(data) == 0 && opts.storedFallback != nil {
			_, storedData, storedSource, ok, ferr := opts.storedFallback(i, id, image.Source, true)
			if ferr != nil {
				return nil, nil, ferr
			}
			// When the current session's own cache already proved a source/CWD
			// conflict (for example rel:/dirA vs rel:/dirB), never let an
			// unpinned legacy relative fallback preempt reading disk in policyCWD.
			if ok && sourceChanged && store.IsRelativeImageSource(image.Source) && policyCWD != "" && storedSource != effectiveSource {
				ok = false
			}
			if ok && len(storedData) > 0 {
				if mime, mimeErr := turnresult.ImageType(storedData); mimeErr == nil {
					asset.MIME, asset.Version, asset.Size, asset.Status = mime, turnresult.Digest(storedData), int64(len(storedData)), "ready"
					data = storedData
					if storedSource != "" {
						storeSource = storedSource
					}
				}
			}
		}
		if len(data) == 0 && image.Source != "" {
			b, candProbe, readErr := resultImageSource(policy, image.Source)
			probe = candProbe
			if readErr != nil && ref.Engine == "agy" && ref.NativeID != "" {
				b, readErr = agyResultImage(ctx, db, ref, image.Source)
			}
			if readErr == nil {
				if mime, mimeErr := turnresult.ImageType(b); mimeErr == nil {
					asset.MIME, asset.Version, asset.Size, asset.Status = mime, turnresult.Digest(b), int64(len(b)), "ready"
					data = b
					storeSource = effectiveSource
				}
			}
		}
		if len(data) == 0 && !sourceChanged && opts.storedFallback != nil {
			_, storedData, storedSource, ok, ferr := opts.storedFallback(i, id, image.Source, false)
			if ferr != nil {
				return nil, nil, ferr
			}
			if ok && len(storedData) > 0 {
				if mime, mimeErr := turnresult.ImageType(storedData); mimeErr == nil {
					asset.MIME, asset.Version, asset.Size, asset.Status = mime, turnresult.Digest(storedData), int64(len(storedData)), "ready"
					data = storedData
					if storedSource != "" {
						storeSource = storedSource
					}
				}
			}
		}
		actual, _, err := db.PutConversationImageAsset(ctx, key, ref, e.TurnID, asset, data, storeSource, opts.mirrorSession, mirrorID, opts.queueUpload, replaceDigest, expectedNativeGen)
		if err != nil {
			return nil, nil, err
		}
		asset = actual
		if asset.Status != "ready" && probe.path != "" {
			retryProbes = append(retryProbes, probe)
		}
		part.Status = asset.Status
		assets = append(assets, asset)
	}
	e.Parts = parts
	return assets, retryProbes, nil
}

type resultQueries struct {
	manager       *session.Manager
	db            *local.Store
	conversations *Conversations
}

func (q resultQueries) resolve(ctx context.Context, key string) (session.Conversation, error) {
	c, err := resolveConversation(ctx, q.manager, q.db, key)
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

func (p *resultImagePolicy) snapshotPreview(blob *turnreview.SnapshotBlob) *turnresult.Content {
	if blob == nil || rawPathTraversesExclude("", blob.Path, p.excludeDirs) {
		return nil
	}
	// Git records paths relative to the physical worktree. Resolve the
	// authorized root only: the file itself may have been removed since.
	contains := func(root string) bool {
		if !filepath.IsAbs(root) {
			return false
		}
		dir, err := filepath.EvalSymlinks(root)
		return err == nil && dir != "/" && store.UnderDir(blob.Path, dir)
	}
	if !contains(p.cwd) && !slices.ContainsFunc(p.workspaceRoots(), contains) {
		return nil
	}
	mime, err := turnresult.ImageType(blob.Data)
	if err != nil {
		return nil
	}
	return &turnresult.Content{Name: filepath.Base(blob.Path), MIME: mime, Version: turnresult.Digest(blob.Data), Data: blob.Data}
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
			if blob := out.Review.Snapshot; blob != nil {
				out.Review.Snapshot = nil
				policy := newResultImagePolicy(c.Managed[i].CWD, q.manager.Root(), q.manager.Config())
				out.Content = policy.snapshotPreview(blob)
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

func (q resultQueries) liveImageAsset(ctx context.Context, c session.Conversation, assetID string) (bool, error) {
	if has, err := q.db.HasConversationImage(ctx, c.ID, assetID); err != nil || has {
		return has, err
	}
	if c.Ref.NativeID == "" {
		return false, nil
	}
	events, tip, _, _, err := q.db.CollectedEventsWithGen(ctx, c.Ref)
	if err != nil {
		return false, err
	}
	q.conversations.recoverNativeMedia(ctx, c.Ref, tip, events)
	for _, item := range events {
		ev := item.Event
		ev.Type = engine.NormalizeType(ev.Type)
		if nativeEventAfterNextChain(ev.Time, c.RootCreated, c.NextChainAt) {
			continue
		}
		if _, imgs := engine.MessageParts(ev.MediaText()); len(imgs) > 0 {
			base := nativeImageIdentity(item.Offset, item.Index, ev)
			for idx := range imgs {
				if imageOccurrence(base, idx) == assetID {
					return true, nil
				}
			}
		}
	}
	return false, nil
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
	if req.AssetID != "" && q.conversations.chainBoundaryReconciled(c) {
		// An attachment already published in this conversation can be
		// served while another transcript holds the reconciliation lock.
		out, err := q.readAsset(ctx, c, req)
		if !errors.Is(err, turnresult.ErrNotFound) {
			return out, err
		}
	}
	c, _, err = q.conversations.snapshot(ctx, req.Key, true)
	if err != nil {
		return turnresult.Reply{}, err
	}
	if req.AssetID != "" {
		return q.readAsset(ctx, c, req)
	}
	return q.summary(ctx, c, req.TurnID, req.Review)
}

func (q resultQueries) readAsset(ctx context.Context, c session.Conversation, req turnresult.Request) (turnresult.Reply, error) {
	if strings.HasPrefix(req.AssetID, "img_") {
		live, lerr := q.liveImageAsset(ctx, c, req.AssetID)
		if lerr != nil {
			return turnresult.Reply{}, lerr
		}
		if !live {
			return turnresult.Reply{}, turnresult.ErrNotFound
		}
	}
	turn, asset, data, err := q.db.ResultAsset(ctx, c.ID, req.AssetID, true)
	if errors.Is(err, turnresult.ErrNotFound) && c.Ref.NativeID != "" {
		// The upload view of a native event uses an ID based on its original
		// file position even when the managed journal has another observation.
		nativeKey := c.Ref.Engine + ":" + c.Ref.NativeID
		if nativeKey != c.ID {
			turn, asset, data, err = q.db.ResultAsset(ctx, nativeKey, req.AssetID, true)
		}
		if errors.Is(err, turnresult.ErrNotFound) {
			if aliases, aerr := q.db.ConversationAliasesForRef(ctx, c.Ref); aerr == nil {
				for _, alias := range aliases {
					if alias == "" || alias == c.ID || alias == nativeKey {
						continue
					}
					if t, a, d, rerr := q.db.ResultAsset(ctx, alias, req.AssetID, true); rerr == nil {
						turn, asset, data, err = t, a, d, nil
						break
					}
				}
			}
		}
	}
	if err != nil {
		return turnresult.Reply{}, err
	}
	if req.TurnID != "" && turn == "" && strings.HasPrefix(req.AssetID, "img_") {
		linked, err := q.db.HasResultTurnImage(ctx, c.ID, req.TurnID, req.AssetID)
		if err != nil {
			return turnresult.Reply{}, err
		}
		if !linked {
			return turnresult.Reply{}, turnresult.ErrNotFound
		}
	} else if (req.TurnID != "" && turn != req.TurnID) || (req.TurnID == "" && strings.HasPrefix(req.AssetID, "file_")) {
		return turnresult.Reply{}, turnresult.ErrNotFound
	}
	if asset.Status != "ready" {
		return turnresult.Reply{}, turnresult.ErrNotFound
	}
	version := asset.Version
	if version == "" && len(data) > 0 {
		version = turnresult.Digest(data)
	}
	content := turnresult.Content{Name: asset.Name, MIME: asset.MIME, Version: version, Data: data}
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
	if c, _, err = q.conversations.snapshot(ctx, req.Key, true); err != nil {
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
