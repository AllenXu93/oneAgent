//go:build darwin || linux

package memory

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	Fact       = "fact"
	Preference = "preference"
)

var preferenceWords = regexp.MustCompile(`(?i)我(更|比较)?(偏好|喜欢|习惯|希望|倾向)|偏好|请用|默认.{0,12}(回复|回答|中文|英文)|以后.{0,10}(回复|回答)|\b(i prefer|i like|my preference|please respond|reply in|prefer)\b`)
var limited = regexp.MustCompile(`(?i)今天|今晚|本周|这周|本星期|本月|这次|本次|临时|暂时|仅限|截止到?|截至|接下来.{0,5}(小时|分钟|天)|\b(today|tonight|temporarily|temporary|for now|until|this (week|month|time)|for the next)\b`)

func (n Note) Type() string {
	if n.Kind != "" {
		return n.Kind
	}
	if !strings.HasPrefix(n.Text, "问题「") && preferenceWords.MatchString(n.Text) {
		return Preference
	}
	return Fact
}
func (n Note) Temporary() bool            { return !n.ExpiresAt.IsZero() }
func (n Note) Expired(now time.Time) bool { return n.Temporary() && !now.Before(n.ExpiresAt) }

// A missing deadline is distinct from a malformed one. Don't turn the latter
// into a permanent note. Relative calendar cutoffs follow the local time zone.
func Deadline(value string, now time.Time) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	var t time.Time
	switch value {
	case "today", "week":
		days := 1
		if value == "week" {
			days = 7 - (int(now.Weekday())+6)%7
		}
		t = time.Date(now.Year(), now.Month(), now.Day()+days, 0, 0, 0, 0, now.Location())
	default:
		var err error
		t, err = time.Parse(time.RFC3339, value)
		if err != nil {
			t, err = time.ParseInLocation("2006-01-02 15:04", value, now.Location())
		}
		if err != nil || len(value) == 16 && t.Format("2006-01-02 15:04") != value {
			return time.Time{}, errors.New("截止时间请填本地时间 YYYY-MM-DD HH:MM 或带时区的 RFC3339 时间")
		}
	}
	if !t.After(now) {
		return time.Time{}, errors.New("截止时间必须晚于当前时间")
	}
	return t.UTC(), nil
}

// Explicit saves can resolve common local calendar limits immediately.
// Background extraction must never start a new lifetime at review time.
func statedDeadline(text string, now time.Time) (time.Time, error) {
	if !limited.MatchString(text) {
		return time.Time{}, nil
	}
	v := strings.ToLower(text)
	for _, w := range []string{"今天", "今晚", "today", "tonight"} {
		if strings.Contains(v, w) {
			return Deadline("today", now)
		}
	}
	for _, w := range []string{"这周", "本周", "本星期", "this week"} {
		if strings.Contains(v, w) {
			return Deadline("week", now)
		}
	}
	return time.Time{}, errors.New("这条记忆有临时限制，请指定截止时间")
}

// AllNotes is for management only. Consumers must resolve overlays before
// ranking, applying the core budget, or shadowing a shared workspace key.
func (b Book) AllNotes() []Note {
	notes := slices.Concat(b.Temporary, b.Notes)
	slices.SortStableFunc(notes, func(a, c Note) int { return c.Updated.Compare(a.Updated) })
	return notes
}
func (b Book) effective(now time.Time) Book {
	active := make([]Note, 0, len(b.Notes)+len(b.Temporary))
	covered := make(map[string]bool)
	for _, n := range b.Temporary {
		if !n.Expired(now) {
			active = append(active, n)
			covered[n.Key] = true
		}
	}
	for _, n := range b.Notes {
		if !covered[n.Key] {
			active = append(active, n)
		}
	}
	b.Notes, b.Temporary = active, nil
	return b
}

func (b *Book) layer(timed bool) *[]Note {
	if timed {
		return &b.Temporary
	}
	return &b.Notes
}

func (b *Book) putNote(n Note) error {
	now := time.Now().UTC()
	if n.Expired(now) {
		return errors.New("截止时间必须晚于当前时间")
	}
	if n.Kind == "" {
		for _, prev := range b.AllNotes() {
			if prev.Key == n.Key {
				n.Kind = prev.Type()
				break
			}
		}
	}
	n.Kind = n.Type()
	n.Updated = now
	n.Text = strings.TrimSpace(n.Text)
	n.ExpiresAt = n.ExpiresAt.UTC()
	layer := b.layer(n.Temporary())
	*layer = slices.DeleteFunc(*layer, func(old Note) bool { return old.Key == n.Key })
	*layer = append([]Note{n}, (*layer)...)
	return nil
}
