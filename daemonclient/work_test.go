//go:build darwin || linux

package daemonclient

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestConnectWorkLeavesMissingStateAbsent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "unused")
	if _, err := ConnectWork(Options{StateDir: dir}); err == nil {
		t.Fatal("connect succeeded without local daemon state")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("connection attempt created local state: %v", err)
	}
}
