//go:build darwin || linux

package daemon

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveSessionFileStaysInsideWorkingDirectory(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "main.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveSessionFile(root, "src/main.go"); err != nil || !strings.HasSuffix(got, filepath.Join("src", "main.go")) {
		t.Fatalf("relative: %q %v", got, err)
	}
	if got, err := resolveSessionFile(root, filepath.Join(root, "src", "main.go")); err != nil || !strings.HasSuffix(got, filepath.Join("src", "main.go")) {
		t.Fatalf("absolute: %q %v", got, err)
	}
	for _, bad := range []string{"../" + filepath.Base(outside) + "/secret", filepath.Join(outside, "secret"), "link", "~/secret", ""} {
		if _, err := resolveSessionFile(root, bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestReadSessionFileContentPreviewsTextAndImages(t *testing.T) {
	dir := t.TempDir()
	text := filepath.Join(dir, "main.go")
	if err := os.WriteFile(text, []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readSessionFileContent(text)
	if err != nil || got.Kind != "text" || got.Content != "package main\n" || got.Truncated {
		t.Fatalf("text: %+v %v", got, err)
	}

	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	image := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(image, png, 0600); err != nil {
		t.Fatal(err)
	}
	got, err = readSessionFileContent(image)
	if err != nil || got.Kind != "image" || got.MIME != "image/png" {
		t.Fatalf("image: %+v %v", got, err)
	}
	if data, err := base64.StdEncoding.DecodeString(got.Data); err != nil || !bytes.Equal(data, png) {
		t.Fatalf("image bytes: %v", err)
	}

	binary := filepath.Join(dir, "blob.bin")
	if err := os.WriteFile(binary, []byte{0, 1, 2}, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = readSessionFileContent(binary); err == nil {
		t.Fatal("previewed a binary file")
	}

	big := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(big, bytes.Repeat([]byte("a"), sessionFileTextLimit+10), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = readSessionFileContent(big)
	if err != nil || !got.Truncated || len(got.Content) != sessionFileTextLimit {
		t.Fatalf("truncated: %d %v %v", len(got.Content), got.Truncated, err)
	}
}
