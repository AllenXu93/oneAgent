package engine

import "strings"

// Watch is a session notification: which session and turn finished, how, and
// the error that stopped it when there was one.
type Watch struct {
	Session string `json:"session"`
	Turn    string `json:"turn,omitempty"`
	Status  string `json:"status"`
	Error   string `json:"error,omitempty"`
}

// watchHeader starts every message `oneagent watch` delivers.
const watchHeader = "[oneAgent session notification]"

// WatchNotice reads a session notification. The daemon writes one fixed text
// for every watch, so a message that does not carry it is an ordinary prompt
// that happens to be quoted, not a notification.
func WatchNotice(text string) (*Watch, bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(text), watchHeader)
	if !found {
		return nil, false
	}
	w := &Watch{}
	lines := strings.Split(strings.TrimSpace(rest), "\n")
fields:
	for i, line := range lines {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "session":
			w.Session = value
		case "turn":
			w.Turn = value
		case "status":
			w.Status = value
		case "error":
			// The error is the rest of the message; it may span lines, and a
			// line inside it is not another field.
			w.Error = strings.TrimSpace(strings.Join(append([]string{value}, lines[i+1:]...), "\n"))
			break fields
		}
	}
	if w.Session == "" {
		return nil, false
	}
	return w, true
}
