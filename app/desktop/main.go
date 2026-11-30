// Command desktop is oneAgent's native desktop client. It lists this machine's
// managed and collected sessions together with the sessions other machines
// uploaded, renders each transcript as structured turns, and continues a
// conversation through the same session manager the CLI uses.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/view"
	"github.com/AllenXu93/oneAgent/app/desktop/resources"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/daemonclient"
	"github.com/AllenXu93/oneAgent/internal/daemonentry"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/postgres"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func main() {
	// MyGo's build hook also enables a bindings probe. It needs no daemon.
	if os.Getenv("MYGO_GENERATE") != "" {
		if err := mygo.App.Run(); err != nil {
			log.Fatal(err)
		}
		return
	}

	// A window opened from Finder or the Dock inherits launchd's PATH, which
	// holds neither Homebrew nor ~/.local/bin. The agents live there, and the
	// node scripts among them need the node beside them, so the path is fixed
	// before a CLI is probed or a session worker is spawned.
	ensurePath()

	// A manager starts a session worker by running the host's own binary again
	// with session.WorkerArg. Without this the GUI would open a whole new
	// window for every collected session it resumes, and each of those would
	// do it again.
	session.ServeWorkerIfRequested()
	daemonentry.ServeIfRequested(func(ctx context.Context, url string) (store.Store, error) {
		return postgres.Open(ctx, url)
	})

	if len(os.Args) == 3 && os.Args[1] == daemonclient.TerminalArg {
		if err := runRemoteTerminal(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	var src source.Source
	real, err := source.Open(context.Background())
	if err != nil {
		// Keep the window usable: the error is shown in the sidebar and the
		// main pane instead of exiting before anything is drawn.
		src = source.Failed(err)
	} else {
		src = real
		defer real.Close()
	}
	app := view.NewDeferred(src)
	mygo.App.OnNotificationClick(app.NotificationClick)

	mygo.App.WhenReady(func() {
		// A process started with go run has no bundle icon, so the Dock
		// would keep the generic exec tile. mygo dev and mygo build read
		// the same PNG from resources/icon.png.
		if err := mygo.App.Dock.SetIcon(resources.IconPNG); err != nil {
			log.Printf("dock icon: %v", err)
		}
		win := mygo.NewWindow(mygo.WindowOptions{
			Title: "oneAgent",
			// The sidebar runs up to the window's top edge and the traffic
			// lights sit over it, as in the reference client; the view keeps
			// its first rows clear of them.
			TitleBarStyle: mygo.TitleBarHidden,
			Width:         1120,
			Height:        760,
			MinWidth:      760,
			MinHeight:     520,
			StateKey:      "main",
			Content:       ui.View(app.View),
		})
		app.Attach(win)
		// The window is on screen before the daemon answers: a daemon that is
		// slow, restarting, or holding a large list delays the rows, not the
		// window.
		app.Start()
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// ensurePath lets the daemon, workers and agents use the CLI shipped with this
// app. The other CLI directories are appended in their usual order.
func ensurePath() {
	executable, _ := os.Executable()
	path := pathWithBundledCLI(os.Getenv("PATH"), executable)
	home, _ := os.UserHomeDir()
	dirs := []string{"/opt/homebrew/bin", "/usr/local/bin"}
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	_ = os.Setenv("PATH", pathWithDirs(path, dirs...))
}

func pathWithBundledCLI(path, executable string) string {
	macOS := filepath.Dir(executable)
	contents := filepath.Dir(macOS)
	if filepath.Base(macOS) != "MacOS" || filepath.Base(contents) != "Contents" {
		return path
	}
	dir := filepath.Join(contents, "Resources", "bin")
	info, err := os.Stat(filepath.Join(dir, "oneagent"))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return path
	}
	if path == "" {
		return dir
	}
	sep := string(os.PathListSeparator)
	first, _, _ := strings.Cut(path, sep)
	if first == dir {
		return path
	}
	return dir + sep + path
}

// pathWithDirs returns path with each dir that it does not already list
// appended, in the order given.
func pathWithDirs(path string, dirs ...string) string {
	have := map[string]bool{}
	for _, dir := range filepath.SplitList(path) {
		have[dir] = true
	}
	for _, dir := range dirs {
		if dir == "" || have[dir] {
			continue
		}
		have[dir] = true
		if path == "" {
			path = dir
			continue
		}
		path += string(os.PathListSeparator) + dir
	}
	return path
}

func runRemoteTerminal(key string) error {
	cfg, err := config.Load("")
	if err != nil {
		return err
	}
	ctx := context.Background()
	client, err := daemonclient.ConnectConversations(ctx, daemonclient.Options{Config: cfg}, "")
	if err != nil {
		return err
	}
	defer client.Close()
	return client.RunTerminal(ctx, key, os.Stdin, os.Stdout)
}
