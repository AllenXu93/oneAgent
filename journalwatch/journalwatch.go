//go:build darwin || linux

// Package journalwatch shares one filesystem watcher among every part of the
// process that watches session journals.
//
// On macOS each watched path costs a file descriptor, and the daemon and each
// live follower would otherwise watch the same session directory separately.
// Here the watch is added once per directory and its events fan out to every
// subscriber, so the cost follows the number of directories rather than the
// number of readers.
package journalwatch

import (
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Event is one filesystem notice. Name is the path that changed; Create says
// a directory entry appeared, which is how a session directory started outside
// this daemon is noticed.
type Event struct {
	Name   string
	Create bool
}

type subscriber struct {
	dir    string
	filter func(Event) bool
	wake   chan Event
}

// Watcher is the process-wide watcher. Its zero value is not usable; call
// Shared.
type Watcher struct {
	mu    sync.Mutex
	watch *fsnotify.Watcher
	subs  map[*subscriber]bool
	refs  map[string]int
	log   io.Writer // nil discards; SetLog replaces it
}

var (
	sharedOnce sync.Once
	shared     *Watcher
)

// Shared returns the process-wide watcher, starting it on first use.
func Shared() *Watcher {
	sharedOnce.Do(func() {
		w := &Watcher{
			subs: map[*subscriber]bool{},
			refs: map[string]int{},
		}
		// Create the watcher before returning, so the first Subscribe can add
		// its directory before the caller's next read; a notice between the
		// read and the Add would otherwise wait for a fallback tick.
		if watch, err := fsnotify.NewWatcher(); err == nil {
			w.watch = watch
		}
		shared = w
		go w.run()
	})
	return shared
}

// SetLog routes the shared watcher's failures to w. The default discards
// them: this is a library, and callers keep working from their fallback ticks.
// A host that has a log, such as the daemon, sets it once before subscribing.
func SetLog(w io.Writer) {
	shared := Shared()
	shared.mu.Lock()
	shared.log = w
	shared.mu.Unlock()
}

// Subscribe wakes the caller when a watched path under dir changes. A nil
// filter accepts every notice. The returned cancel must be called when the
// subscription is no longer needed; the directory watch is removed with the
// last subscriber. Cancelling closes the returned channel.
//
// A nil channel means the directory could not be watched — usually because it
// does not exist yet. The caller's fallback tick covers it, and it should try
// again on its next refresh.
func (w *Watcher) Subscribe(dir string, filter func(Event) bool) (<-chan Event, func()) {
	sub := &subscriber{dir: filepath.Clean(dir), filter: filter, wake: make(chan Event, 1)}
	w.mu.Lock()
	if w.watch != nil {
		if w.refs[sub.dir] == 0 {
			if err := w.watch.Add(sub.dir); err != nil {
				if w.log != nil {
					io.WriteString(w.log, "journal watch: "+err.Error()+"\n")
				}
				w.mu.Unlock()
				return nil, func() {}
			}
		}
	}
	w.subs[sub] = true
	w.refs[sub.dir]++
	w.mu.Unlock()

	var once sync.Once
	return sub.wake, func() {
		once.Do(func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			delete(w.subs, sub)
			close(sub.wake)
			w.refs[sub.dir]--
			if w.refs[sub.dir] == 0 {
				delete(w.refs, sub.dir)
				if w.watch != nil {
					_ = w.watch.Remove(sub.dir)
				}
			}
		})
	}
}

// run owns one fsnotify watcher at a time and recreates it after a failure,
// adding every directory that still has subscribers.
func (w *Watcher) run() {
	for {
		w.mu.Lock()
		watch := w.watch
		if watch == nil {
			var err error
			watch, err = fsnotify.NewWatcher()
			if err != nil {
				w.mu.Unlock()
				w.report(err)
				time.Sleep(time.Second)
				continue
			}
			w.watch = watch
		}
		dirs := make([]string, 0, len(w.refs))
		for dir := range w.refs {
			dirs = append(dirs, dir)
		}
		w.mu.Unlock()
		for _, dir := range dirs {
			if err := watch.Add(dir); err != nil {
				w.report(err)
			}
		}
		w.loop(watch)
		w.mu.Lock()
		if w.watch == watch {
			w.watch = nil
		}
		w.mu.Unlock()
		_ = watch.Close()
		time.Sleep(time.Second)
	}
}

func (w *Watcher) loop(watch *fsnotify.Watcher) {
	for {
		select {
		case event, ok := <-watch.Events:
			if !ok {
				return
			}
			w.dispatch(event)
		case err, ok := <-watch.Errors:
			if !ok {
				return
			}
			w.report(err)
		}
	}
}

func (w *Watcher) dispatch(event fsnotify.Event) {
	if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Rename|fsnotify.Remove) == 0 {
		return
	}
	notice := Event{Name: event.Name, Create: event.Op&fsnotify.Create != 0}
	dir := filepath.Dir(filepath.Clean(event.Name))
	w.mu.Lock()
	defer w.mu.Unlock()
	for sub := range w.subs {
		if sub.dir != dir || (sub.filter != nil && !sub.filter(notice)) {
			continue
		}
		select {
		case sub.wake <- notice:
		default:
		}
	}
}

func (w *Watcher) report(err error) {
	if err == nil {
		return
	}
	w.mu.Lock()
	log := w.log
	w.mu.Unlock()
	if log != nil {
		io.WriteString(log, "journal watch: "+err.Error()+"\n")
	}
}
