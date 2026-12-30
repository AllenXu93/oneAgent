package engine

import (
	"strings"
	"testing"
)

func TestCodexArchive(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		archived   bool
		want       string
		fail       bool
	}{
		{"archive", "ok", true, "thread/archive", false},
		{"restore", "archived", false, "thread/unarchive", false},
		{"already archived", "archived", true, "", false},
		{"already restored", "ok", false, "", false},
		{"running", "archive-active", true, "", true},
		{"refused", "archive-error", true, "thread/archive", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, codexDriver{}, tc.mode)
			a, ok := h.driver.(SessionArchiver)
			if !ok {
				t.Fatal("missing Codex archive adapter")
			}
			req := h.request(false)
			err := a.SetArchived(t.Context(), ArchiveTarget{NativeID: fakeForkID, Bin: req.Bin, Env: req.Env}, tc.archived)
			if (err != nil) != tc.fail {
				t.Fatal(err, h.logged())
			}
			calls := h.logged()
			if !strings.Contains(calls, `"method":"thread/read"`) || !strings.Contains(calls, `"threadId":"`+fakeForkID+`"`) {
				t.Fatal(calls)
			}
			for _, method := range []string{"thread/archive", "thread/unarchive", "turn/start", "thread/resume", "thread/fork", "thread/start"} {
				if strings.Contains(calls, `"method":"`+method+`"`) != (method == tc.want) {
					t.Fatal(calls)
				}
			}
		})
	}
}
