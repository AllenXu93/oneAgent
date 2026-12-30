package message

import (
	"net/url"
	"slices"
	"strings"
)

// SessionLink describes a destination, never a CLI action or a local file.
type SessionLink struct{ Engine, Machine, ID, Turn string }

func validID(id string) bool { return id != "" && !strings.ContainsAny(id, "/\\\x00\r\n\t ") }

func (c Codec) ParseLink(u *url.URL) (SessionLink, bool) {
	var d SessionLink
	if u.User != nil || u.Scheme != c.Scheme && !slices.Contains(c.Aliases, u.Scheme) {
		return d, false
	}
	switch u.Host {
	case "thread", "threads", "session", "sessions", "conversation", "conversations":
	default:
		return d, false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return d, false
	}
	d.Engine = c.Scheme
	if c.Scheme == "oneagent" {
		d.Engine = q.Get("engine")
	}
	d.ID = strings.TrimPrefix(u.Path, "/")
	if d.ID == "" {
		d.ID = q.Get("session")
	}
	if d.ID == "" {
		d.ID = q.Get("id")
	}
	if !validID(d.ID) {
		return d, false
	}
	d.Turn = q.Get("turn")
	if d.Turn == "" {
		d.Turn = q.Get("turnId")
	}
	if d.Turn == "" {
		d.Turn = strings.TrimPrefix(u.Fragment, "turn=")
	}
	d.Machine = q.Get("machine")
	return d, true
}

func (c Codec) FormatLink(d SessionLink) string {
	if !validID(d.ID) || c.Scheme == "" || c.SessionHost == "" || (c.Scheme != "oneagent" && d.Engine != "" && d.Engine != c.Scheme) {
		return ""
	}
	u := url.URL{Scheme: c.Scheme, Host: c.SessionHost, Path: "/" + d.ID}
	q := url.Values{}
	if d.Machine != "" {
		q.Set("machine", d.Machine)
	}
	if d.Turn != "" {
		q.Set("turn", d.Turn)
	}
	if c.Scheme == "oneagent" && d.Engine != "" {
		q.Set("engine", d.Engine)
	}
	u.RawQuery = q.Encode()
	return u.String()
}
