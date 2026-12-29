package source

import "errors"

// WorkspaceDefaults only describes new local conversations. The key is a
// local registration ID, never a display name, remote group or filesystem path.
type WorkspaceDefaults struct {
	Engine string `json:"engine"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

func (s *Sessions) WorkspaceDefaults(id string) WorkspaceDefaults {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return s.prefs.WorkspaceDefaults[id]
}

func (s *Sessions) SetWorkspaceDefaults(id string, d WorkspaceDefaults) error {
	if id == "" {
		return errors.New("缺少工作空间 ID")
	}
	var value any
	if d.Engine != "" {
		value = d
	}
	if err := s.saveOne("workspace_defaults", id, value); err != nil {
		return err
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if d.Engine == "" {
		delete(s.prefs.WorkspaceDefaults, id)
		return nil
	}
	if s.prefs.WorkspaceDefaults == nil {
		s.prefs.WorkspaceDefaults = make(map[string]WorkspaceDefaults)
	}
	s.prefs.WorkspaceDefaults[id] = d
	return nil
}
