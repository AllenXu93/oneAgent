//go:build darwin || linux

package cli

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type storageProcessSnapshot struct {
	checked   bool
	cwd       map[string]bool
	paths     map[string]bool
	openTrees map[string]bool
	inodes    map[storageIdentity]bool
}

type storageProcessWarnings struct{ any bool }

func (w *storageProcessWarnings) Write(p []byte) (int, error) {
	w.any = w.any || len(p) != 0
	return len(p), nil
}

func storageOpenFiles(ctx context.Context, roots []string) storageProcessSnapshot {
	snapshot := storageProcessSnapshot{
		cwd: map[string]bool{}, paths: map[string]bool{}, inodes: map[storageIdentity]bool{}, openTrees: map[string]bool{},
	}
	if len(roots) == 0 {
		return snapshot
	}
	scanCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(scanCtx, "lsof", "-nP", "-a", "-u", strconv.Itoa(os.Geteuid()), "-F0pfnDti")
	var warnings storageProcessWarnings
	cmd.Stderr = &warnings
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return snapshot
	}
	stop := context.AfterFunc(scanCtx, func() { _ = stdout.Close() })
	defer stop()
	snapshot.read(stdout, roots, os.Getpid(), cmd.Process.Pid)
	snapshot.checked = cmd.Wait() == nil && !warnings.any
	return snapshot
}

func (s *storageProcessSnapshot) read(input io.Reader, roots []string, self, scanner int) {
	reader := bufio.NewReader(input)
	var process int
	var name, descriptor, kind string
	var id storageIdentity
	record := func() {
		if process == 0 || process == self || process == scanner || name == "" || !strings.HasPrefix(name, "/") {
			return
		}
		if kind == "REG" && id.inode != 0 && id.device != 0 {
			s.inodes[id] = true
		}
		for _, root := range roots {
			if !storageWithin(root, name) {
				continue
			}
			if descriptor == "cwd" && kind == "DIR" {
				s.cwd[name] = true
			}
			if kind == "REG" {
				s.paths[name] = true
				for parent := filepath.Dir(name); storageWithin(root, parent) && !s.openTrees[parent]; parent = filepath.Dir(parent) {
					s.openTrees[parent] = true
				}
			}
			return
		}
	}
	for {
		field, err := reader.ReadString(0)
		if err != nil {
			record()
			return
		}
		if strings.HasPrefix(field, "\n") {
			record()
			field = strings.TrimPrefix(field, "\n")
			name, descriptor, kind, id = "", "", "", storageIdentity{}
		}
		value := strings.TrimSuffix(field, "\x00")
		if len(value) == 0 {
			continue
		}
		switch value[0] {
		case 'p':
			process, _ = strconv.Atoi(value[1:])
		case 'f':
			descriptor = value[1:]
		case 't':
			kind = value[1:]
		case 'D':
			id.device, _ = strconv.ParseUint(value[1:], 0, 64)
		case 'i':
			id.inode, _ = strconv.ParseUint(value[1:], 10, 64)
		case 'n':
			name = storageSystemPath(value[1:])
		}
	}
}
