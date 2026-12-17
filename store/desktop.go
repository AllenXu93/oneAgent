package store

import "encoding/json"

// DesktopEntry addresses one preference, session property or unread turn.
// A missing Value deletes only that key. Revision orders read marks and flags.
type DesktopEntry struct {
	Kind     string          `json:"kind"`
	Key      string          `json:"key"`
	Value    json.RawMessage `json:"value,omitempty"`
	Revision int64           `json:"revision,omitempty"`
}

type DesktopUpdate struct {
	ImportDigest string         `json:"import_digest,omitempty"`
	Entries      []DesktopEntry `json:"entries"`
}
