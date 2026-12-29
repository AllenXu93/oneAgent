package source

import (
	"context"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

// uiPrefs caches the database rows used by the window. JSON tags describe the legacy import.
type uiPrefs struct {
	WorkspaceDefaults map[string]WorkspaceDefaults `json:"-"`
	Display           DisplayPreferences           `json:"-"`
	Reviewer          Reviewer                     `json:"reviewer,omitzero"`
	Paper             PaperMarks                   `json:"paper_marks,omitzero"`
	AgentDefaults     map[string]AgentDefaults     `json:"agent_defaults,omitempty"`
	SessionSpeed      map[string]string            `json:"session_speed,omitempty"`
	Pinned            map[string]store.SessionFlag `json:"-"`
	Followed          map[string]store.SessionFlag `json:"-"`
	Titles            map[string]string            `json:"titles,omitempty"`
	Archived          map[string]bool              `json:"archived,omitempty"`
	ReadAt            map[string]time.Time         `json:"read_at,omitempty"`
	// UnreadCompletions keeps each unseen turn, including those in a session
	// that the desktop has already marked read at the session level.
	UnreadCompletions []TurnCompletion `json:"unread_completions,omitempty"`
	// Theme is the window's color palette; empty means the default.
	Theme string `json:"theme,omitempty"`
	// Bubble is the user message bubble's style: empty or "blue" is the
	// default tint, "gray" is the neutral one.
	Bubble      string `json:"bubble,omitempty"`
	AgentIsland bool   `json:"-"`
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

// setKey sets or removes a key of one of the maps, keeping only active flags.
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

func setAlias(m *map[string]string, key, value string) {
	if *m == nil {
		*m = map[string]string{}
	}
	if value != "" {
		(*m)[key] = value
		return
	}
	delete(*m, key)
}

// migratePrefs moves old source-based keys once their canonical row is known.
func (s *Sessions) migratePrefs(key string, aliases ...string) {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	var c changes
	p := &s.prefs
	pin, follow := p.Pinned[key], p.Followed[key]
	title, read, archived, speed := p.Titles[key], p.ReadAt[key], p.Archived[key], p.SessionSpeed[key]
	for _, alias := range aliases {
		if alias == key || alias == "m:" {
			continue
		}
		if v, ok := p.Pinned[alias]; ok {
			if v.At > pin.At {
				pin = v
			}
			c.set("pinned", alias, nil)
		}
		if v, ok := p.Followed[alias]; ok {
			if v.At > follow.At {
				follow = v
			}
			c.set("followed", alias, nil)
		}
		if p.Archived[alias] {
			archived = true
			c.set("archived", alias, nil)
		}
		if v, ok := p.Titles[alias]; ok {
			if title == "" {
				title = v
			}
			c.set("titles", alias, nil)
		}
		if v, ok := p.ReadAt[alias]; ok {
			if v.After(read) {
				read = v
			}
			c.set("read_at", alias, nil)
		}
		if v, ok := p.SessionSpeed[alias]; ok {
			if speed == "" {
				speed = v
			}
			c.set("session_speed", alias, nil)
		}
	}
	if pin != p.Pinned[key] {
		c.set("pinned", key, pin)
	}
	if follow != p.Followed[key] {
		c.set("followed", key, follow)
	}
	if title != p.Titles[key] {
		c.set("titles", key, title)
	}
	if read.After(p.ReadAt[key]) {
		c.set("read_at", key, read)
	}
	if archived != p.Archived[key] {
		c.set("archived", key, archived)
	}
	if speed != p.SessionSpeed[key] {
		c.set("session_speed", key, speed)
	}
	if len(c.entries) == 0 || s.save(c) != nil {
		return
	}
	for _, alias := range aliases {
		if alias == key || alias == "m:" {
			continue
		}
		delete(p.Pinned, alias)
		delete(p.Followed, alias)
		delete(p.ReadAt, alias)
		delete(p.Titles, alias)
		delete(p.Archived, alias)
		delete(p.SessionSpeed, alias)
	}
	if pin.At > 0 {
		p.Pinned[key] = pin
	}
	if follow.At > 0 {
		p.Followed[key] = follow
	}
	if title != "" {
		p.Titles[key] = title
	}
	if !read.IsZero() {
		p.ReadAt[key] = read
	}
	if archived {
		p.Archived[key] = true
	}
	if speed != "" {
		setAlias(&p.SessionSpeed, key, speed)
	}
}

// Reviewer remembers the choice of agent, never a recipient from another task.
type Reviewer struct {
	Engine string `json:"engine"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

func (s *Sessions) LastReviewer() Reviewer {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return s.prefs.Reviewer
}

func (s *Sessions) SetLastReviewer(r Reviewer) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if s.prefs.Reviewer == r {
		return nil
	}
	if err := s.saveOne("reviewer", "", r); err != nil {
		return err
	}
	s.prefs.Reviewer = r
	return nil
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
	if defaults == (AgentDefaults{}) {
		if err := s.saveOne("agent_defaults", key, nil); err != nil {
			return err
		}
		delete(s.prefs.AgentDefaults, key)
	} else {
		if err := s.saveOne("agent_defaults", key, defaults); err != nil {
			return err
		}
		s.prefs.AgentDefaults[key] = defaults
	}
	return nil
}

func PendingRemoteSpeedKey(machine, managedID string) string {
	return "remote-speed:" + machine + ":" + managedID
}

func (s *Sessions) SessionSpeed(key string) string {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return s.prefs.SessionSpeed[key]
}

func (s *Sessions) SetSessionSpeed(key, speed string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if s.prefs.SessionSpeed[key] == speed {
		return nil
	}
	var value any
	if speed != "" {
		value = speed
	}
	if err := s.saveOne("session_speed", key, value); err != nil {
		return err
	}
	setAlias(&s.prefs.SessionSpeed, key, speed)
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
	if s.prefs.UsageAliases[reported] == target {
		return nil
	}
	var value any
	if target != "" {
		value = target
	}
	if err := s.saveOne("usage_aliases", reported, value); err != nil {
		return err
	}
	setAlias(&s.prefs.UsageAliases, reported, target)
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
	var c changes
	c.paper(s.prefs.Paper, m)
	if err := s.save(c); err != nil {
		return err
	}
	s.prefs.Paper = m
	return nil
}
