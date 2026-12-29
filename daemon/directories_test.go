//go:build darwin || linux

package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/gateway"
	"github.com/AllenXu93/oneAgent/store/coordinator"
)

func browseFixture(t *testing.T) (*daemon, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "allowed")
	for _, name := range []string{"a b/child", "项目", ".hidden", "blocked/sub"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "blocked"), filepath.Join(root, "internal")); err != nil {
		t.Fatal(err)
	}
	d := &daemon{}
	d.cfg.Remote.AcceptCommands = true
	d.cfg.Remote.BrowseRoots = []string{root, root, "/"}
	d.cfg.Collect.ExcludeDirs = []string{filepath.Join(root, "blocked")}
	return d, root
}

func TestBrowseDirectories(t *testing.T) {
	d, root := browseFixture(t)
	for _, tc := range []struct {
		path, parent string
		want         []string
	}{
		{"", "", []string{root}},
		{root, "", []string{"a b", "项目"}},
		{root + "/a b", root, []string{"child"}},
		{root + "/a b/child", root + "/a b", []string{}},
	} {
		page, err := d.browseDirectories(t.Context(), tc.path, "")
		if err != nil || page.Path != tc.path || page.Parent != tc.parent || page.Entries == nil || !slices.Equal(page.Entries, tc.want) {
			t.Fatalf("%+v, err=%v", page, err)
		}
	}
	for _, path := range []string{"/", "..", root + "/..", root + "/file", root + "/.hidden", root + "/link", root + "/internal", root + "/blocked/sub", root + "/a b/../blocked", root + "2", root + "/missing"} {
		if _, err := d.browseDirectories(t.Context(), path, ""); !errors.Is(err, errBrowse) {
			t.Errorf("%s: %v", path, err)
		}
	}
	t.Setenv("HOME", root)
	d.cfg.Remote.BrowseRoots = nil
	if page, err := d.browseDirectories(t.Context(), "", ""); err != nil || !slices.Equal(page.Entries, []string{root}) {
		t.Fatalf("default roots: %+v %v", page, err)
	}
	d.cfg.Remote.BrowseRoots = []string{}
	if page, err := d.browseDirectories(t.Context(), "", ""); err != nil || len(page.Entries) > 0 {
		t.Fatalf("disabled roots: %+v %v", page, err)
	}
	d.cfg.Remote.AcceptCommands = false
	if _, err := d.browseDirectories(t.Context(), "", ""); err == nil {
		t.Fatal("commands disabled")
	}
}

func TestBrowseRootCannotBeRedirected(t *testing.T) {
	d, root := browseFixture(t)
	if err := os.Rename(root, root+"-orig"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(root), root); err != nil {
		t.Fatal(err)
	}
	if page, err := d.browseDirectories(t.Context(), "", ""); err != nil || len(page.Entries) != 0 {
		t.Fatalf("redirected root was exposed: %+v %v", page, err)
	}
}

func TestBrowseDirectoryPages(t *testing.T) {
	d, root := browseFixture(t)
	for n := 0; n < 130; n++ {
		if err := os.Mkdir(filepath.Join(root, fmt.Sprintf("project-%03d", n)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	var all []string
	after := ""
	for i := 0; i < 4; i++ {
		page, err := d.browseDirectories(t.Context(), root, after)
		if err != nil || len(page.Entries) > 64 {
			t.Fatalf("page: %+v %v", page, err)
		}
		all = append(all, page.Entries...)
		if page.Next == "" {
			break
		}
		after = page.Next
	}
	if !slices.IsSorted(all) || len(slices.Compact(all)) != 132 || len(all) != 132 {
		t.Fatalf("paging: %v", all)
	}
}

func TestBrowseDirectoriesThroughGateway(t *testing.T) {
	d, root := browseFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, err := coordinator.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d.cfg.Machine = "dev"
	d.sink = db
	if err := db.Heartbeat(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	g, err := gateway.New(gateway.Options{Store: db, Tokens: map[string]gateway.Token{"test": {Secret: "fixture-control", Control: true}}})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"path": root})
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/machines/dev/directories", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer fixture-control")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); g.ServeHTTP(rec, req) }()
	for {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-done:
			var page directoryPage
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &page) != nil || !slices.Equal(page.Entries, []string{"a b", "项目"}) {
				t.Fatalf("%d: %s", rec.Code, rec.Body.String())
			}
			if _, _, _, err := db.Result(ctx, 1); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("listing retained: %v", err)
			}
			return
		case <-time.After(15 * time.Millisecond):
			if err := d.commandsOnce(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
}
