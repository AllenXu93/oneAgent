//go:build darwin || linux

package memory

import (
	"strings"
	"testing"
	"time"
)

func TestValidityAndWorkspaceFallback(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	ctx := t.Context()
	s, err := Open(root, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.configure(ctx, true, Policy{Global: true, Recall: true, InjectSkill: true, Mode: "manual", Daily: true, At: "03:00"}); err != nil {
		t.Fatal(err)
	}
	save := func(store Store, n Note) {
		t.Helper()
		if _, e := store.SetNote(ctx, n); e != nil {
			t.Fatal(e)
		}
	}
	save(globalStore(root), Note{Key: "theme", Kind: Preference, Text: "shared-red"})
	save(s, Note{Key: "language", Kind: Preference, Text: "base-zh", Pinned: true})
	end := time.Now().Add(time.Hour).UTC()
	save(s, Note{Key: "language", Kind: Preference, Text: "temp-en", ExpiresAt: end})
	save(s, Note{Key: "theme", Kind: Preference, Text: "temp-blue", ExpiresAt: end})
	save(s, Note{Key: "machine", Kind: Fact, Text: "temp-server", ExpiresAt: end, Pinned: true})
	if _, e := s.Tidy(ctx); e != nil {
		t.Fatal(e)
	}
	check := func(active bool) {
		t.Helper()
		b, e := s.Read()
		if e != nil {
			t.Fatal(e)
		}
		if len(b.AllNotes()) != 4 {
			t.Fatal("lost history")
		}
		msg, _, e := ForSession(ctx, root, dir, "", "hello", true, true)
		if e != nil {
			t.Fatal(e)
		}
		for _, token := range []string{"temp-en", "temp-blue", "temp-server", `"expires_at":`} {
			if strings.Contains(msg, token) != active {
				t.Fatal(msg)
			}
		}
		for _, token := range []string{"base-zh", "shared-red"} {
			if strings.Contains(msg, token) == active {
				t.Fatal(msg)
			}
		}
		for _, q := range []string{"language", "theme", "machine"} {
			hits, e := s.SkillSearch(b, q)
			if e != nil {
				t.Fatal(e)
			}
			if q == "machine" && !active {
				if len(hits) != 0 {
					t.Fatal(hits)
				}
				continue
			}
			if len(hits) != 1 || hits[0].Temporary() != active {
				t.Fatal(q, hits)
			}
		}
		if len(b.Search("temp")) > 0 != active || len(b.Recall("temp")) > 1 != active {
			t.Fatal("ranking", b)
		}
	}
	check(true)
	b, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(b.effective(end.Add(-time.Nanosecond)).Notes) != 3 || len(b.effective(end).Notes) != 1 {
		t.Fatal("expiry boundary")
	}
	// Advance past the deadline without a daemon, daily tidy, or real-time sleep.
	_, err = s.update(ctx, func(b *Book) error {
		for i := range b.Temporary {
			b.Temporary[i].ExpiresAt = time.Now().Add(-time.Hour).UTC()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	check(false)
	if _, err = s.Forget(ctx, "language"); err != nil {
		t.Fatal(err)
	}
	b, err = s.Read()
	if err != nil || len(b.AllNotes()) != 2 {
		t.Fatal("forget both", err, b)
	}
}

func TestTemporalWrites(t *testing.T) {
	ctx := t.Context()
	root, dir := t.TempDir(), t.TempDir()
	s, err := Open(root, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.configure(ctx, true, Policy{InjectSkill: true, Recall: true, Mode: "manual", At: "03:00"}); err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{"记住：语言=我偏好中文", "记住：语言=今天用英文"} {
		if _, k, e := ForSession(ctx, root, dir, "", prompt, false, true); e != nil || k != "语言" {
			t.Fatal(e, k)
		}
	}
	b, err := s.Read()
	if err != nil || len(b.Temporary) != 1 || len(b.Notes) != 1 || b.Temporary[0].Kind != Preference || b.Notes[0].Text != "我偏好中文" {
		t.Fatal(b, err)
	}
	if _, e := s.Learn(ctx, "draft", "暂时用新集群", "s", "turn_1"); e == nil {
		t.Fatal("ambiguous deadline")
	}
	if _, e := s.Learn(ctx, "draft", "本周只用新集群", "s", "turn_1"); e != nil {
		t.Fatal(e)
	}
	if _, e := s.LearnNote(ctx, Note{Key: "语言", Kind: Preference, Text: "日语", ExpiresAt: time.Now().Add(time.Hour)}, "s", "turn_1"); e == nil {
		t.Fatal("overrode manual note")
	}
	for _, n := range []Note{{Key: "bad", Kind: "unknown", Text: "bad"}, {Key: "bad", Text: "bad", ExpiresAt: time.Now().Add(-time.Hour)}, {Key: "语言", Kind: Fact, Text: "invalid"}} {
		if _, e := s.SetNote(ctx, n); e == nil {
			t.Fatal("invalid", n)
		}
	}
	var auto Book
	auto.learn(job{Lines: []string{"我喜欢简短回答", "项目部署使用 Go", "我们团队本周只用 staging"}, Turn: "turn_1", Finished: time.Now()}, []int{0, 1, 2})
	if len(auto.Notes) != 2 || auto.Search("回答")[0].Kind != Preference || auto.Search("项目")[0].Kind != Fact {
		t.Fatal(auto)
	}
	results, e := reviewFindings(ForkRequest{}, ForkResult{Output: `[{"kind":"fact","user":"项目使用 Go"},{"kind":"preference","user":"默认中文"}]`, Evidence: []Exchange{{User: "本周项目使用 Go"}, {User: "默认中文"}}})
	if e != nil || len(results) != 1 || results[0].Kind != Preference {
		t.Fatal(e, results)
	}
}

func TestDeadline(t *testing.T) {
	zone, e := time.LoadLocation("America/New_York")
	if e != nil {
		t.Fatal(e)
	}
	now := time.Date(2026, 3, 8, 0, 0, 0, 0, zone)
	for _, value := range []string{"today", "week", "2026-03-09 00:00", "2026-03-09T04:00:00Z"} {
		got, e := Deadline(value, now)
		if e != nil || got.Sub(now) != 23*time.Hour {
			t.Fatal(value, got, e)
		}
	}
	for _, value := range []string{"yesterday", "2026-03-08 00:00", "2026-02-29 10:15", "2026-03-08 02:30"} {
		if _, e := Deadline(value, now); e == nil {
			t.Fatal(value)
		}
	}
}

func TestMemoryClassifier(t *testing.T) {
	lines := []string{"默认绿色", "主干是 trunk", "问题「测试失败」"}
	for _, v := range []selection{{Facts: []int{-1}}, {Preferences: []int{len(lines)}}, {Facts: []int{1}, Preferences: []int{1}}} {
		if _, e := v.kinds(lines); e == nil {
			t.Fatal("accepted malformed response", v)
		}
	}
	kinds, e := (selection{Facts: []int{1}, Preferences: []int{0, 2}}).kinds(lines)
	if e != nil || kinds[0] != Preference || kinds[1] != Fact || kinds[2] != Fact {
		t.Fatal(kinds, e)
	}
}
