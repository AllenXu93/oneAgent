package source

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

// Only the daemon opens SQLite. The window holds a read cache and writes
// changes per key so a stale window cannot replace another window's data.
type desktopStore interface {
	DesktopState(context.Context) ([]store.DesktopEntry, error)
	SaveDesktopState(context.Context, store.DesktopUpdate) error
}

type changes struct {
	entries []store.DesktopEntry
	err     error
}

func (c *changes) set(kind, key string, value any) {
	if c.err != nil {
		return
	}
	e := store.DesktopEntry{Kind: kind, Key: key}
	if value != nil {
		e.Value, c.err = json.Marshal(value)
		switch v := value.(type) {
		case time.Time:
			if !v.IsZero() {
				e.Revision = v.UnixNano()
			}
		case store.SessionFlag:
			e.Revision = v.At
		}
	}
	c.entries = append(c.entries, e)
}

func diffMap[T any](c *changes, kind string, before, after map[string]T) {
	for key := range before {
		if _, ok := after[key]; !ok {
			c.set(kind, key, nil)
		}
	}
	for key, value := range after {
		if old, ok := before[key]; !ok || !reflect.DeepEqual(old, value) {
			c.set(kind, key, value)
		}
	}
}

func (c *changes) paper(before, after PaperMarks) {
	diffMap(c, "place", before.Places, after.Places)
	diffMap(c, "bookmarks", before.Bookmarks, after.Bookmarks)
	diffMap(c, "highlights", before.Highlights, after.Highlights)
}

func (c *changes) unread(before, after []TurnCompletion) {
	// Keep one row per turn, independent of the session-level read time.
	old := make(map[string]TurnCompletion, len(before))
	for _, item := range before {
		old[item.Session+"\x00"+item.TurnID] = item
	}
	for _, item := range after {
		key := item.Session + "\x00" + item.TurnID
		if previous, ok := old[key]; !ok || previous != item {
			c.set("unread", key, item)
		}
		delete(old, key)
	}
	for key := range old {
		c.set("unread", key, nil)
	}
}

func (s *Sessions) save(c changes) error {
	if c.err != nil {
		return c.err
	}
	if len(c.entries) == 0 {
		return nil
	}
	if s.state == nil {
		return errors.New("桌面状态数据库未连接")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return s.state.SaveDesktopState(ctx, store.DesktopUpdate{Entries: c.entries})
}

func (s *Sessions) saveOne(kind, key string, value any) error {
	var c changes
	c.set(kind, key, value)
	return s.save(c)
}

func decodeMap[T any](m *map[string]T, e store.DesktopEntry) error {
	var v T
	if err := json.Unmarshal(e.Value, &v); err != nil {
		return err
	}
	if *m == nil {
		*m = make(map[string]T)
	}
	(*m)[e.Key] = v
	return nil
}

func (p *uiPrefs) decode(e store.DesktopEntry) error {
	switch e.Kind {
	case "pinned":
		return decodeMap(&p.Pinned, e)
	case "followed":
		return decodeMap(&p.Followed, e)
	case "titles":
		return decodeMap(&p.Titles, e)
	case "archived":
		return decodeMap(&p.Archived, e)
	case "read_at":
		return decodeMap(&p.ReadAt, e)
	case "reviewer":
		return json.Unmarshal(e.Value, &p.Reviewer)
	case "agent_defaults":
		return decodeMap(&p.AgentDefaults, e)
	case "session_speed":
		return decodeMap(&p.SessionSpeed, e)
	case "usage_aliases":
		return decodeMap(&p.UsageAliases, e)
	case "place":
		return decodeMap(&p.Paper.Places, e)
	case "bookmarks":
		return decodeMap(&p.Paper.Bookmarks, e)
	case "highlights":
		return decodeMap(&p.Paper.Highlights, e)
	case "unread":
		var item TurnCompletion
		if err := json.Unmarshal(e.Value, &item); err != nil {
			return err
		}
		p.UnreadCompletions = append(p.UnreadCompletions, item)
	case "theme":
		return json.Unmarshal(e.Value, &p.Theme)
	case "bubble":
		return json.Unmarshal(e.Value, &p.Bubble)
	case "chat_appearance":
		return json.Unmarshal(e.Value, &p.Display.Appearance)
	case "chat_behavior":
		return json.Unmarshal(e.Value, &p.Display.Behavior)
	case "workspace_defaults":
		return decodeMap(&p.WorkspaceDefaults, e)
	case "workspace_display":
		return json.Unmarshal(e.Value, &p.Display.Workspace)
	case "island_privacy":
		return json.Unmarshal(e.Value, &p.Display.IslandPrivacy)
	case "agent_island":
		return json.Unmarshal(e.Value, &p.AgentIsland)
	case "header_autohide":
		return json.Unmarshal(e.Value, &p.HeaderAutoHide)
	case "notifications":
		return json.Unmarshal(e.Value, &p.Notifications)
	case "engines":
		return json.Unmarshal(e.Value, &p.Engines)
	case "initialized":
		return json.Unmarshal(e.Value, &p.Initialized)
	}
	return nil
}

func loadPrefs(ctx context.Context, db desktopStore) (uiPrefs, error) {
	entries, err := db.DesktopState(ctx)
	if err != nil {
		return uiPrefs{}, err
	}
	var p uiPrefs
	for _, e := range entries {
		if err := p.decode(e); err != nil {
			return uiPrefs{}, fmt.Errorf("读取 %s: %w", e.Kind, err)
		}
	}
	return p, nil
}

// importPrefs is the sole reader of the old file. The daemon commits the
// import exactly once, including when two windows launch simultaneously.
func importPrefs(ctx context.Context, db desktopStore) error {
	dir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "oneagent", "desktop.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var legacy struct {
		uiPrefs
		Pinned   map[string]bool `json:"pinned"`
		Followed map[string]bool `json:"followed"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if !json.Valid(data) || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return fmt.Errorf("%s 内容无效，已保留原文件", path)
	}
	if err := decoder.Decode(&legacy); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var c changes
	p := legacy.uiPrefs
	// A legacy flag has no timestamp. Never override a later explicit choice.
	for key, v := range legacy.Pinned {
		c.set("pinned", key, store.SessionFlag{Value: v, At: 1})
	}
	for key, v := range legacy.Followed {
		c.set("followed", key, store.SessionFlag{Value: v, At: 1})
	}
	diffMap(&c, "titles", nil, p.Titles)
	diffMap(&c, "archived", nil, p.Archived)
	diffMap(&c, "read_at", nil, p.ReadAt)
	diffMap(&c, "agent_defaults", nil, p.AgentDefaults)
	diffMap(&c, "session_speed", nil, p.SessionSpeed)
	diffMap(&c, "usage_aliases", nil, p.UsageAliases)
	c.paper(PaperMarks{}, p.Paper)
	c.unread(nil, p.UnreadCompletions)
	c.set("theme", "", p.Theme)
	c.set("bubble", "", p.Bubble)
	c.set("header_autohide", "", p.HeaderAutoHide)
	c.set("initialized", "", p.Initialized)
	if p.Notifications != nil {
		c.set("notifications", "", *p.Notifications)
	}
	if p.Engines != nil {
		c.set("engines", "", p.Engines)
	}
	if c.err != nil {
		return c.err
	}
	if err := db.SaveDesktopState(ctx, store.DesktopUpdate{ImportDigest: fmt.Sprintf("%x", sha256.Sum256(data)), Entries: c.entries}); err != nil {
		return err
	}
	current, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !bytes.Equal(current, data) {
		return fmt.Errorf("迁移期间 %s 被修改，已保留原文件", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
