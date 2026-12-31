package source

// DisplayPreferences are local to the desktop. Zero values preserve the
// original layout, queue policy and sidebar for existing installations.
type DisplayPreferences struct {
	IslandPrivacy bool
	Appearance    ChatAppearance
	Behavior      ChatBehavior
	Workspace     WorkspaceDisplay
}

type ChatAppearance struct {
	FontSize         float32
	CodeSize         float32
	LineHeight       float32
	Monospace        bool
	ToolboxCollapsed bool
	Width            string
}

type ChatBehavior struct {
	PromptSuggestions bool
	PreferSteer       bool
	KeepPosition      bool
	DisableHistory    bool
}

type WorkspaceDisplay struct {
	UnreadPanel       string // empty follows window height, otherwise "open" or "closed"
	StartInWorkspaces bool
	ShowEmpty         bool
	HideSubagents     bool
}

func (s *Sessions) DisplayPreferences() DisplayPreferences {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return s.prefs.Display
}

// Keep independent windows from overwriting unrelated settings groups.
func (s *Sessions) SetDisplayPreferences(next DisplayPreferences) error {
	prev := s.DisplayPreferences()
	var c changes
	if next.IslandPrivacy != prev.IslandPrivacy {
		c.set("island_privacy", "", next.IslandPrivacy)
	}
	if next.Appearance != prev.Appearance {
		c.set("chat_appearance", "", next.Appearance)
	}
	if next.Behavior != prev.Behavior {
		c.set("chat_behavior", "", next.Behavior)
	}
	if next.Workspace != prev.Workspace {
		c.set("workspace_display", "", next.Workspace)
	}
	if err := s.save(c); err != nil {
		return err
	}
	s.prefsMu.Lock()
	s.prefs.Display = next
	s.prefsMu.Unlock()
	return nil
}
