package source

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// uiPrefs is the desktop's own state: the choices that belong to the window
// rather than to the session stores. A managed session keeps its name in the
// store; a collected one has no place for a name, so its title lives here.
type uiPrefs struct {
	Paper         PaperMarks               `json:"paper_marks,omitzero"`
	AgentDefaults map[string]AgentDefaults `json:"agent_defaults,omitempty"`
	Pinned        map[string]bool          `json:"pinned,omitempty"`
	Followed      map[string]bool          `json:"followed,omitempty"`
	Titles        map[string]string        `json:"titles,omitempty"`
	Archived      map[string]bool          `json:"archived,omitempty"`
	ReadAt        map[string]time.Time     `json:"read_at,omitempty"`
	// UnreadCompletions keeps each unseen turn, including those in a session
	// that the desktop has already marked read at the session level.
	UnreadCompletions []TurnCompletion `json:"unread_completions,omitempty"`
	// Theme is the window's color palette; empty means the default.
	Theme string `json:"theme,omitempty"`
	// Bubble is the user message bubble's style: empty or "blue" is the
	// default tint, "gray" is the neutral one.
	Bubble string `json:"bubble,omitempty"`
	// HeaderAutoHide keeps the session header's toolbar hidden until the
	// pointer rests on the header.
	HeaderAutoHide bool `json:"header_autohide,omitempty"`
	// Notifications gates OS banners for completed turns. Nil means on: an
	// existing window gains the setting without first turning it off.
	Notifications *bool `json:"notifications,omitempty"`
	// UsageAliases maps a model id a gateway reports onto the model whose
	// price it should be billed at. A gateway may resell a model under a name
	// the price sheet does not know, and only the user can say what it is.
	UsageAliases map[string]string `json:"usage_aliases,omitempty"`
	// Engines is the last catalog read. It lets the new-conversation window
	// and the composer offer agents and models before the CLIs answer, which
	// can take seconds.
	Engines []EngineInfo `json:"engines,omitempty"`
	// Initialized is set after the first list. Until then every session is
	// taken as read: a fresh window must not open with years of unread rows.
	Initialized bool `json:"initialized,omitempty"`
}

// prefsPath is the file under the user's config directory. It is deliberately
// not in the state directory: deleting oneAgent's state must not need the
// window to forget a pinned row, and the window may run before any state
// exists.
func prefsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "oneagent", "desktop.json"), nil
}

func loadPrefs() uiPrefs {
	p := uiPrefs{}
	path, err := prefsPath()
	if err != nil {
		return p
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return p
	}
	_ = json.Unmarshal(data, &p)
	return p
}

func savePrefs(p uiPrefs) error {
	path, err := prefsPath()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("创建配置目录: %w", err)
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err = os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// setKey sets or removes a key of one of the maps, keeping the file compact.
func setKey(m *map[string]bool, key string, value bool) {
	if *m == nil {
		*m = map[string]bool{}
	}
	if value {
		(*m)[key] = true
		return
	}
	delete(*m, key)
}

func setTitle(m *map[string]string, key, value string) {
	if *m == nil {
		*m = map[string]string{}
	}
	if value != "" {
		(*m)[key] = value
		return
	}
	delete(*m, key)
}

// migratePrefs carries window preferences forward from the old source-based keys.
func (s *Sessions) migratePrefs(key string, aliases ...string) {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	changed := false
	for _, alias := range aliases {
		if alias == key {
			continue
		}
		if s.prefs.Pinned[alias] {
			setKey(&s.prefs.Pinned, key, true)
			delete(s.prefs.Pinned, alias)
			changed = true
		}
		if s.prefs.Archived[alias] {
			setKey(&s.prefs.Archived, key, true)
			delete(s.prefs.Archived, alias)
			changed = true
		}
		if title, ok := s.prefs.Titles[alias]; ok {
			if s.prefs.Titles[key] == "" {
				setTitle(&s.prefs.Titles, key, title)
			}
			delete(s.prefs.Titles, alias)
			changed = true
		}
		if at, ok := s.prefs.ReadAt[alias]; ok {
			if at.After(s.prefs.ReadAt[key]) {
				s.prefs.ReadAt[key] = at
			}
			delete(s.prefs.ReadAt, alias)
			changed = true
		}
	}
	if changed {
		_ = savePrefs(s.prefs)
	}
}

// agentPrefsKey normalizes the local machine so settings and new-chat use the same key.
func (s *Sessions) agentPrefsKey(machine, agent string) string {
	if machine == "" {
		machine = s.cfg.Machine
	}
	return machine + "\x00" + agent
}

func (s *Sessions) AgentDefaults(machine, agent string) AgentDefaults {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return s.prefs.AgentDefaults[s.agentPrefsKey(machine, agent)]
}

func (s *Sessions) SetAgentDefaults(machine, agent string, defaults AgentDefaults) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	key := s.agentPrefsKey(machine, agent)
	if s.prefs.AgentDefaults == nil {
		s.prefs.AgentDefaults = map[string]AgentDefaults{}
	}
	previous, existed := s.prefs.AgentDefaults[key]
	if defaults == (AgentDefaults{}) {
		delete(s.prefs.AgentDefaults, key)
	} else {
		s.prefs.AgentDefaults[key] = defaults
	}
	if err := savePrefs(s.prefs); err != nil {
		if existed {
			s.prefs.AgentDefaults[key] = previous
		} else {
			delete(s.prefs.AgentDefaults, key)
		}
		return err
	}
	return nil
}

// UsageAliases is the model mapping the usage page applies, copied so the
// caller cannot change the live preferences while they are being read.
func (s *Sessions) UsageAliases(context.Context) map[string]string {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	out := make(map[string]string, len(s.prefs.UsageAliases))
	for reported, target := range s.prefs.UsageAliases {
		out[reported] = target
	}
	return out
}

// SetUsageAlias prices one reported model id as target. An empty target
// removes the mapping, leaving the id on automatic pricing.
func (s *Sessions) SetUsageAlias(_ context.Context, reported, target string) error {
	reported = strings.TrimSpace(reported)
	if reported == "" {
		return nil
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	previous, existed := s.prefs.UsageAliases[reported]
	if previous == target {
		return nil
	}
	if s.prefs.UsageAliases == nil {
		s.prefs.UsageAliases = map[string]string{}
	}
	if target == "" {
		delete(s.prefs.UsageAliases, reported)
	} else {
		s.prefs.UsageAliases[reported] = target
	}
	if err := savePrefs(s.prefs); err != nil {
		if existed {
			s.prefs.UsageAliases[reported] = previous
		} else {
			delete(s.prefs.UsageAliases, reported)
		}
		return err
	}
	return nil
}

// PaperPlace identifies a paragraph independently of the current window width.
type PaperPlace struct {
	Row, Message string
	Block        int
	Fingerprint  string
	Pinned       bool
}

// PaperRange is a byte range in the original Markdown. Text verifies the
// anchor before painting when a transcript has been refreshed.
type PaperRange struct {
	Start, End int
	Text       string
}

type PaperBookmark struct {
	Place   PaperPlace
	Excerpt string `json:",omitempty"`
	Note    string `json:",omitempty"`
}

type PaperMarks struct {
	Bookmarks  map[string][]PaperBookmark `json:",omitempty"`
	Places     map[string]PaperPlace
	Highlights map[string][]PaperRange
}

func (s *Sessions) PaperMarks() PaperMarks {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return s.prefs.Paper
}

func (s *Sessions) SetPaperMarks(m PaperMarks) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	prev := s.prefs.Paper
	s.prefs.Paper = m
	if err := savePrefs(s.prefs); err != nil {
		s.prefs.Paper = prev
		return err
	}
	return nil
}
