package engine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/internal/testwait"
)

// cliVersionCache holds the version printed by each binary. The key includes the
// resolved path and the file's modification time, so installing a new version over the
// same path is a new key.
var cliVersionCache sync.Map // map[versionKey]string

type versionKey struct {
	path    string
	modTime int64
}

const versionWait = 5 * time.Second

var versionNumber = regexp.MustCompile(`\b(\d+)\.(\d+)\.(\d+)\b`)

// cliVersion asks a CLI for its version once per binary. It returns an empty string
// when the CLI does not answer with a version; that answer is cached too, so a CLI
// that cannot say is not asked on every turn. env is the environment the CLI would
// run with.
func cliVersion(bin string, env []string) string {
	if bin == "" {
		return ""
	}
	path, err := filepath.EvalSymlinks(bin)
	if err != nil {
		path = bin
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	key := versionKey{path: path, modTime: info.ModTime().UnixNano()}
	if version, ok := cliVersionCache.Load(key); ok {
		return version.(string)
	}
	version := probeVersion(bin, env)
	cliVersionCache.Store(key, version)
	return version
}

// probeVersion runs `<bin> --version` and takes the first version number in its output.
// Some CLIs print it to stderr or exit nonzero after printing it.
func probeVersion(bin string, env []string) string {
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Budget(versionWait))
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = env
	data, _ := cmd.CombinedOutput()
	if match := versionNumber.FindSubmatch(data); match != nil {
		return fmt.Sprintf("%s.%s.%s", match[1], match[2], match[3])
	}
	return ""
}

// versionAtLeast reports whether version, as parsed by probeVersion, is min or newer.
// An unknown version is never new enough.
func versionAtLeast(version, min string) bool {
	got, ok := parseVersion(version)
	if !ok {
		return false
	}
	want, ok := parseVersion(min)
	if !ok {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return got[i] > want[i]
		}
	}
	return true
}

func parseVersion(version string) ([3]int, bool) {
	var parts [3]int
	fields := strings.Split(version, ".")
	if len(fields) != 3 {
		return parts, false
	}
	for i, field := range fields {
		value, err := strconv.Atoi(field)
		if err != nil {
			return parts, false
		}
		parts[i] = value
	}
	return parts, true
}
