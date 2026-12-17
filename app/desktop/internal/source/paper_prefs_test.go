package source

import (
	"reflect"
	"testing"
)

func TestPaperMarksSurviveReload(t *testing.T) {
	db := testState(t)
	s := &Sessions{state: db}
	if err := s.SetTheme(t.Context(), "paper"); err != nil {
		t.Fatal(err)
	}
	m := PaperMarks{Places: map[string]PaperPlace{"session": {Row: "turn", Message: "msg", Block: 2, Fingerprint: "abc", Pinned: true}}, Highlights: map[string][]PaperRange{"msg": {{Start: 2, End: 5, Text: "字"}}}}
	m.Bookmarks = map[string][]PaperBookmark{"session": {{Place: m.Places["session"], Excerpt: "原段落", Note: "记得复核"}, {Place: PaperPlace{Row: "later", Message: "reply", Pinned: true}, Note: "第二处"}}}
	if err := s.SetPaperMarks(m); err != nil {
		t.Fatal(err)
	}
	got := savedPrefs(t, db)
	if !reflect.DeepEqual(m, got.Paper) || got.Theme != "paper" {
		t.Fatalf("reloaded %+v", got)
	}
	if err := s.SetPaperMarks(PaperMarks{}); err != nil {
		t.Fatal(err)
	}
	if got = savedPrefs(t, db); len(got.Paper.Bookmarks)+len(got.Paper.Highlights)+len(got.Paper.Places) != 0 || got.Theme != "paper" {
		t.Fatal("removal was not saved")
	}
}
