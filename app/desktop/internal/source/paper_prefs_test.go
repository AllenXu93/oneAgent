package source

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPaperMarksSurviveReload(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("AppData", dir)
	path, err := prefsPath()
	if err != nil || !strings.HasPrefix(path, dir+string(filepath.Separator)) {
		t.Fatalf("unexpected test prefs path %q", path)
	}
	s := &Sessions{}
	s.prefs.Theme = "paper"
	m := PaperMarks{Places: map[string]PaperPlace{"session": {Row: "turn", Message: "msg", Block: 2, Fingerprint: "abc", Pinned: true}}, Highlights: map[string][]PaperRange{"msg": {{Start: 2, End: 5, Text: "字"}}}}
	m.Bookmarks = map[string][]PaperBookmark{"session": {{Place: m.Places["session"], Excerpt: "原段落", Note: "记得复核"}, {Place: PaperPlace{Row: "later", Message: "reply", Pinned: true}, Note: "第二处"}}}
	if err := s.SetPaperMarks(m); err != nil {
		t.Fatal(err)
	}
	got := loadPrefs()
	if !reflect.DeepEqual(m, got.Paper) || got.Theme != "paper" {
		t.Fatalf("reloaded %+v", got)
	}
	if err := s.SetPaperMarks(PaperMarks{}); err != nil {
		t.Fatal(err)
	}
	if got = loadPrefs(); len(got.Paper.Bookmarks)+len(got.Paper.Highlights)+len(got.Paper.Places) != 0 || got.Theme != "paper" {
		t.Fatal("removal was not saved")
	}
}
