//go:build darwin || linux

package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	sess "github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// Labels are set at creation, changed with session set, and select rows in a list.
func TestLabelsInTheCLI(t *testing.T) {
	h := newHarness(t)
	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--cwd", filepath.Dir(h.fake),
		"--label", "host=senate", "--label", "purpose=chat", "--", "first")
	if code != 0 {
		t.Fatalf("new: %s", out)
	}
	var started sess.Session
	if err := json.Unmarshal([]byte(out), &started); err != nil {
		t.Fatalf("new output %q: %v", out, err)
	}
	if started.Labels["host"] != "senate" {
		t.Fatalf("labels = %+v", started.Labels)
	}
	h.waitFor(started.ID, sess.StatusCompleted)
	listed := func(label string) []store.Session {
		t.Helper()
		out, code := h.cli("session", "list", "--managed", "--all", "--label", label)
		if code != 0 {
			t.Fatalf("list: %s", out)
		}
		var rows []store.Session
		if err := json.Unmarshal([]byte(out), &rows); err != nil {
			t.Fatalf("list output %q: %v", out, err)
		}
		return rows
	}
	if rows := listed("host=senate"); len(rows) != 1 || rows[0].ManagedID != started.ID || rows[0].Labels["purpose"] != "chat" {
		t.Fatalf("rows = %+v", rows)
	}
	if rows := listed("host=other"); len(rows) != 0 {
		t.Fatalf("other host = %+v", rows)
	}

	if out, code = h.cli("session", "set", "--label", "purpose=route", started.ID); code != 0 {
		t.Fatalf("set: %s", out)
	}
	if out, code = h.cli("session", "set", "--unlabel", "host", started.ID); code != 0 {
		t.Fatalf("unlabel: %s", out)
	}
	out, code = h.cli("session", "show", started.ID)
	if code != 0 {
		t.Fatalf("show: %s", out)
	}
	var changed sess.Session
	if err := json.Unmarshal([]byte(out), &changed); err != nil {
		t.Fatal(err)
	}
	if changed.Labels["purpose"] != "route" {
		t.Fatalf("labels = %+v", changed.Labels)
	}
	if _, ok := changed.Labels["host"]; ok {
		t.Fatalf("labels = %+v", changed.Labels)
	}
}

// The host's own request fields reach the CLI.
func TestNewRequestFlagsReachTheCLI(t *testing.T) {
	h := newHarness(t)
	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--cwd", filepath.Dir(h.fake),
		"--system-prompt", "be brief", "--", "first")
	if code != 0 {
		t.Fatalf("new: %s", out)
	}
	var started sess.Session
	if err := json.Unmarshal([]byte(out), &started); err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "echo first")
	if argv := h.argv(); !strings.Contains(argv, "--system-prompt be brief") {
		t.Fatalf("argv = %s", argv)
	}
}

// What cannot cross the database is refused instead of silently dropped.
func TestLocalOnlyFlagsStayHere(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{
		{"new", "--machine", "other", "--label", "a=b", "--", "text"},
		{"new", "--machine", "other", "--system-prompt", "x", "--", "text"},
		{"session", "send", "--machine", "other", "--image", h.fake, "id", "text"},
		{"session", "list", "--remote", "--label", "a=b"},
	} {
		if out, code := h.main(args...); code == 0 {
			t.Fatalf("%v: %s", args, out)
		}
	}
}

// A CLI that cannot take a system prompt is refused when the session is started.
func TestSystemPromptRefusedForAgy(t *testing.T) {
	h := newHarness(t)
	out, code := h.cli("new", "--engine", "agy", "--bin", h.fake,
		"--cwd", filepath.Dir(h.fake), "--system-prompt", "be brief", "--", "first")
	if code == 0 || !strings.Contains(out, "system prompt") {
		t.Fatalf("new: %s", out)
	}
}
