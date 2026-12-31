package source

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/pkg/daemonclient"
	"github.com/AllenXu93/oneAgent/session"
)

func TestMain(m *testing.M) {
	session.ServeWorkerIfRequested()
	os.Exit(m.Run())
}

func TestBTWLegacyDaemon(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	home := t.TempDir()
	t.Setenv("HOME", home)
	bin := filepath.Join(home, "claude")
	log := filepath.Join(home, "args")
	t.Setenv("ONEAGENT_BIN_CLAUDE", bin)
	t.Setenv("FAKE_ARGS", log)
	if err := os.WriteFile(bin, []byte(fakecli.Claude), 0700); err != nil {
		t.Fatal(err)
	}
	m, err := session.NewManager(session.Options{})
	if err != nil {
		t.Fatal(err)
	}
	path, err := m.DaemonSocket()
	if err != nil {
		t.Fatal(err)
	}
	listen, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	srv := &http.Server{Handler: mux}
	go srv.Serve(listen)
	defer srv.Close()
	client, err := daemonclient.ConnectConversations(ctx, daemonclient.Options{}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	src := &Sessions{conversations: client}
	row := model.Session{Key: "parent-key", Engine: "claude", NativeID: "parent", CWD: home}
	branch, answer, err := src.AsideTurn(ctx, row, "", "side question", nil)
	args, _ := os.ReadFile(log)
	if err != nil || branch == "" || answer != "ok" || strings.Count(string(args), "--fork-session") != 1 {
		t.Fatalf("answer=%q err=%v args=%s", answer, err, args)
	}
	var draft string
	next, answer, err := src.AsideTurn(ctx, row, branch, "deltas", func(e engine.Event) {
		if e.Type == engine.TypeAssistantDelta {
			draft += e.Text
		}
	})
	if draft != "hello" {
		t.Fatalf("legacy worker did not stream: %q %v", draft, err)
	}
	args, _ = os.ReadFile(log)
	if err != nil || next != branch || answer != "ok" || strings.Count(string(args), "--fork-session") != 1 || !strings.Contains(string(args), "--resume native-1") {
		t.Fatalf("legacy resume: branch=%q answer=%q err=%v args=%s", next, answer, err, args)
	}
	// WaitTurn can return before the worker finishes writing session metadata.
	locks, _ := filepath.Glob(filepath.Join(m.Root(), "*", "worker.lock"))
	for _, path := range locks {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	mux.HandleFunc("POST /fleet/btw/turn", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "already started", http.StatusGatewayTimeout)
	})
	if _, _, err = src.AsideTurn(ctx, row, branch, "never retry", nil); err == nil {
		t.Fatal("unexpected success after timeout")
	}
	more, _ := os.ReadFile(log)
	if string(more) != string(args) {
		t.Fatal("duplicated a request of unknown status")
	}
}
