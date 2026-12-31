//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/collect"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/fsnotify/fsnotify"
)

const (
	// collectionFallback re-stats the files already known. A content change
	// costs one stat; only a changed size or mtime reads the new bytes.
	collectionFallback = time.Minute
	// collectionDiscovery walks the roots and refreshes driver metadata. It
	// also finds files and directories whose create event was dropped, but a
	// full walk every minute is not what an idle daemon should pay.
	collectionDiscovery = 5 * time.Minute
	collectionDebounce  = 50 * time.Millisecond
	maxCollectionPaths  = 4096
)

// Read notifications even during discovery and a slow initial import. A crowded
// queue is equivalent to a missed notification and has the same repair path.
type collectionChanges struct {
	mu     sync.Mutex
	wake   chan struct{}
	paths  map[string]fsnotify.Op
	repair bool
}

func (c *collectionChanges) add(path string, op fsnotify.Op) {
	c.mu.Lock()
	if path == "" || len(c.paths) >= maxCollectionPaths {
		c.repair, c.paths = true, nil
	}
	if !c.repair {
		c.paths[path] |= op
	}
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *collectionChanges) take() (map[string]fsnotify.Op, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	paths, repair := c.paths, c.repair
	c.paths, c.repair = make(map[string]fsnotify.Op), false
	return paths, repair
}

type collectionRoot struct {
	collect.Root
	plan    engine.SessionWatchPlan
	dirs    []string
	sources map[string]collect.Source
}

type collectorWatch struct {
	daemon *daemon
	file   *fsnotify.Watcher
	roots  []collectionRoot
	metaAt map[string]time.Time
}

// metadataRefreshEvery spaces out the sidecar-driven metadata refresh. A CLI
// process keeps writing its state databases while it runs (heartbeats, logs),
// so an unthrottled refresh re-reads every session's title and project several
// times a second; neither changes that often.
const metadataRefreshEvery = 5 * time.Second

// metadataDue reports whether a root's metadata may be refreshed now. The
// caller passes the time so tests can move it.
func (c *collectorWatch) metadataDue(root string, now time.Time) bool {
	if last, ok := c.metaAt[root]; ok && now.Sub(last) < metadataRefreshEvery {
		return false
	}
	if c.metaAt == nil {
		c.metaAt = make(map[string]time.Time)
	}
	c.metaAt[root] = now
	return true
}

func newCollectorWatch(d *daemon) *collectorWatch {
	c := &collectorWatch{daemon: d}
	for _, root := range collect.Roots(d.cfg) {
		plan := root.Files.WatchPlan()
		c.roots = append(c.roots, collectionRoot{Root: root, plan: plan, dirs: plan.WatchDirectories(root.Path)})
	}
	return c
}

func (c *collectorWatch) run(ctx context.Context, ready chan<- struct{}, fallback time.Duration) {
	d := c.daemon
	changes := collectionChanges{wake: make(chan struct{}, 1), paths: make(map[string]fsnotify.Op)}
	logError := func(err error) {
		if err != nil && ctx.Err() == nil {
			fmt.Fprintln(d.log, "collect:", err)
		}
	}
	watch, err := fsnotify.NewWatcher()
	logError(err)
	if err == nil {
		c.file = watch
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				select {
				case event, ok := <-watch.Events:
					if !ok {
						return
					}
					path := filepath.Clean(event.Name)
					if c.relevant(path, event.Op) {
						changes.add(path, event.Op)
					}
				case err, ok := <-watch.Errors:
					if !ok {
						return
					}
					logError(err)
					changes.add("", 0)
				}
			}
		}()
		defer func() {
			_ = watch.Close()
			<-done
		}()
		logError(c.addAncestor(d.root))
	}
	logError(c.sync(ctx, nil, true))
	logError(d.collection.drain(ctx, local.Key{}))
	logError(d.recordManaged(ctx))
	close(ready)

	poll := time.NewTicker(fallback)
	defer poll.Stop()
	discover := time.NewTicker(collectionDiscovery)
	defer discover.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			logError(c.stat(ctx))
		case <-discover.C:
			logError(c.sync(ctx, nil, true))
		case <-changes.wake:
			timer := time.NewTimer(collectionDebounce)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			paths, repair := changes.take()
			logError(c.sync(ctx, paths, repair))
		}
	}
}

// stat checks the files discovery already found. It is the one-minute
// fallback: a missed write is caught by size and mtime, and an unchanged file
// is never read. A new file or directory waits for the watcher or for the
// slower discovery pass.
func (c *collectorWatch) stat(ctx context.Context) error {
	var sources []collect.Source
	for i := range c.roots {
		for _, source := range c.roots[i].sources {
			sources = append(sources, source)
		}
	}
	return c.daemon.collectSources(ctx, sources, true)
}

// sync runs on one goroutine. Transcripts known to still occupy their path take
// the direct read path. Changes in directory structure or source selection are
// resolved through the corresponding driver before any new events are stored.
func (c *collectorWatch) sync(ctx context.Context, paths map[string]fsnotify.Op, repair bool) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var failures []error
	var sources []collect.Source
	if repair {
		for i := range c.roots {
			failures = append(failures, c.register(ctx, &c.roots[i]))
		}
	}
	workspaceChange := paths[filepath.Join(c.daemon.root, workspace.FileName)] != 0
	for i := range c.roots {
		root := &c.roots[i]
		dirty := make(map[string]collect.Source)
		discover, register, metadata := repair, false, false
		for path, op := range paths {
			rel, inside := pathWithin(root.Path, path)
			if inside {
				transcript, sidecar := root.plan.Match(rel)
				metadata = metadata || sidecar
				if transcript {
					if source, known := root.sources[path]; known && op&(fsnotify.Create|fsnotify.Rename|fsnotify.Remove) == 0 {
						dirty[path] = source
					} else {
						discover = true
					}
				}
			}
			if op&(fsnotify.Create|fsnotify.Rename|fsnotify.Remove) != 0 && root.directoryChange(path) {
				discover, register = true, true
			}
		}
		if register && !repair {
			failures = append(failures, c.register(ctx, root))
		}
		if discover {
			var err error
			dirty, err = c.discover(ctx, root, dirty, paths, repair)
			failures = append(failures, err)
		} else if metadata && c.metadataDue(root.Path, time.Now()) {
			if reader, ok := root.Files.(engine.SessionMetadata); ok {
				rows := make([]collect.Source, 0, len(root.sources))
				for _, source := range root.sources {
					rows = append(rows, source)
				}
				reader.RefreshMetadata(root.Path, rows)
				var oldProjects, newProjects *engine.SessionProjects
				if len(rows) > 0 {
					oldProjects, newProjects = root.sources[rows[0].Path].Projects, rows[0].Projects
				}
				projectsChanged := !reflect.DeepEqual(oldProjects, newProjects)
				for _, source := range rows {
					old := root.sources[source.Path]
					root.sources[source.Path] = source
					if projectsChanged || old.Title != source.Title || old.State != source.State || old.CWD != source.CWD || dirty[source.Path].Path != "" {
						dirty[source.Path] = source
					}
				}
			}
		}
		if workspaceChange {
			dirty = root.sources
		}
		for _, source := range dirty {
			sources = append(sources, source)
		}
	}
	failures = append(failures, c.daemon.collectSources(ctx, sources, repair || workspaceChange))
	return errors.Join(failures...)
}

func (c *collectorWatch) discover(ctx context.Context, root *collectionRoot, dirty map[string]collect.Source, paths map[string]fsnotify.Op, repair bool) (map[string]collect.Source, error) {
	files, err := root.Discover()
	if err != nil {
		return root.sources, err
	}
	current := make(map[string]collect.Source, len(files))
	active := make(map[local.Key]bool, len(files))
	var projects *engine.SessionProjects
	if len(files) > 0 {
		projects = files[0].Projects
	}
	var oldProjects *engine.SessionProjects
	for _, source := range root.sources {
		oldProjects = source.Projects
		break
	}
	projectsChanged := !reflect.DeepEqual(oldProjects, projects)
	for _, source := range files {
		source.Path = filepath.Clean(source.Path)
		current[source.Path] = source
		active[local.Key{Engine: source.Engine, NativeID: source.NativeID}] = true
		if repair {
			continue
		}
		old, known := root.sources[source.Path]
		if !known || projectsChanged || old.Title != source.Title || old.State != source.State || old.CWD != source.CWD {
			dirty[source.Path] = source
			continue
		}
		for path := range paths {
			if _, within := pathWithin(path, source.Path); within {
				dirty[source.Path] = source
				break
			}
		}
	}
	previous := root.sources
	root.sources = current
	if repair {
		if err := c.daemon.collection.drainMissing(ctx, root.Engine, active); err != nil {
			return current, err
		}
		err := c.daemon.db.MarkMissingNativeSources(ctx, root.Engine, active)
		if err == nil {
			// The align may have hidden rows; those keys are no longer named.
			c.daemon.bus.PublishList()
		}
		return current, err
	}
	var failures []error
	for path, old := range previous {
		if _, stillPresent := current[path]; !stillPresent {
			delete(dirty, path)
		}
		key := local.Key{Engine: old.Engine, NativeID: old.NativeID}
		if !active[key] {
			if err := c.daemon.collection.drain(ctx, key); err != nil {
				failures = append(failures, err)
				continue
			}
			if err := c.daemon.db.MarkMissingNativeSource(ctx, key); err != nil {
				failures = append(failures, err)
			} else {
				c.daemon.publishNative(key)
			}
		}
	}
	return dirty, errors.Join(failures...)
}

func (c *collectorWatch) relevant(path string, op fsnotify.Op) bool {
	if op&(fsnotify.Create|fsnotify.Write|fsnotify.Rename|fsnotify.Remove) == 0 {
		return false
	}
	if path == filepath.Join(c.daemon.root, workspace.FileName) {
		return true
	}
	structure := op&(fsnotify.Create|fsnotify.Rename|fsnotify.Remove) != 0
	for i := range c.roots {
		root := &c.roots[i]
		if rel, inside := pathWithin(root.Path, path); inside {
			if transcript, sidecar := root.plan.Match(rel); transcript || sidecar {
				return true
			}
		}
		if structure {
			for _, dir := range root.dirs {
				if _, above := pathWithin(path, dir); above {
					return true
				}
			}
			for _, tree := range root.plan.Trees {
				if _, inside := pathWithin(filepath.Join(root.Path, tree), path); inside {
					return true
				}
			}
		}
	}
	return false
}

func pathWithin(dir, path string) (string, bool) {
	relative, err := filepath.Rel(dir, path)
	return relative, err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func (r *collectionRoot) directoryChange(path string) bool {
	for _, dir := range r.dirs {
		if _, above := pathWithin(path, dir); above {
			return true
		}
	}
	for _, tree := range r.plan.Trees {
		if _, inside := pathWithin(filepath.Join(r.Path, tree), path); inside {
			// A removed directory cannot be statted. Disappearance of a known
			// descendant is sufficient to rescan its source selection.
			if info, err := os.Stat(path); err == nil {
				return info.IsDir()
			}
			for source := range r.sources {
				if source != path {
					if _, below := pathWithin(path, source); below {
						return true
					}
				}
			}
		}
	}
	return false
}

func (c *collectorWatch) addAncestor(path string) error {
	if c.file == nil {
		return nil
	}
	var home string
	if runtime.GOOS == "darwin" {
		home, _ = os.UserHomeDir()
	}
	for {
		// kqueue opens each child of a watched directory. Watching the user's
		// home or its ancestors can block on unrelated protected folders.
		// Periodic discovery still detects roots created under these paths.
		if home != "" {
			if _, containsHome := pathWithin(path, home); containsHome {
				return nil
			}
		}
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return c.file.Add(path)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return nil
		}
		path = parent
	}
}

func (c *collectorWatch) register(ctx context.Context, root *collectionRoot) error {
	if c.file == nil {
		return nil
	}
	var failures []error
	for _, dir := range root.dirs {
		// The parent sees a recursive root (re)appear after deletion or rename.
		failures = append(failures, c.addAncestor(filepath.Dir(dir)), c.addAncestor(dir))
	}
	for _, tree := range root.plan.Trees {
		path := filepath.Join(root.Path, tree)
		err := filepath.WalkDir(path, func(path string, entry os.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					failures = append(failures, err)
				}
				return nil
			}
			if entry.IsDir() {
				rel, relErr := filepath.Rel(root.Path, path)
				if relErr != nil || !root.plan.Relevant(rel) {
					// Nothing this plan reads lives below it. Watching it
					// anyway would arm a descriptor per file inside.
					return filepath.SkipDir
				}
				failures = append(failures, c.file.Add(path))
			}
			return nil
		})
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}
