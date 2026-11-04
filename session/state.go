//go:build darwin || linux

package session

// Private state directories and worker sockets. Copied from Senate runner/state.go.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"
)

var validID = regexp.MustCompile(`^[a-f0-9]{24}$`)

func stateDir(path string) (string, error) {
	if path == "" {
		root, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(root, ".local", "state", "oneagent")
	}
	root, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if err = privateDir(root); err != nil {
		return "", err
	}
	return root, nil
}

func privateDir(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	return checkPrivateDir(path, "状态")
}

func existingPrivateDir(path string) error {
	return checkPrivateDir(path, "运行时")
}

func checkPrivateDir(path, kind string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s路径必须是实际目录: %s", kind, path)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("%s目录不属于当前用户: %s", kind, path)
	}
	if info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("%s目录权限必须为 0700，请选择专用目录: %s", kind, path)
	}
	return nil
}

func sessionDir(root, id string) (string, error) {
	if !validID.MatchString(id) {
		return "", fail(ErrInvalid, "无效 Session ID: %q", id)
	}
	path := filepath.Join(root, id)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", kindError{err, ErrNotFound}
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("Session 目录无效")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("Session 目录权限不安全")
	}
	return path, nil
}

func socketPath(root, id string) (string, error) {
	if !validID.MatchString(id) {
		return "", errors.New("无效 Session ID")
	}
	runtimeDir, err := socketRuntimeDir(root)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonical + "\x00" + id))
	path := filepath.Join(runtimeDir, hex.EncodeToString(sum[:20])+".sock")
	if !unixSocketPathFits(path) {
		return "", errors.New("控制 socket 路径超过系统限制")
	}
	return path, nil
}

// socketRuntimeDir is shared by the worker and later commands for one state directory.
// MkdirTemp gives the directory an unpredictable name so another user cannot pre-create
// it. The parent is the first usable directory from runtimeParent that is short enough
// for a Unix socket. That is never the fixed /tmp/oneagent-<uid> path.
func socketRuntimeDir(root string) (string, error) {
	lockPath := filepath.Join(root, ".socket-root.lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return "", err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	pointer := filepath.Join(root, "socket-root")
	if dir, err := readSocketRoot(pointer); err == nil {
		return dir, nil
	}
	parent, err := runtimeParent()
	if err != nil {
		return "", err
	}
	created, err := os.MkdirTemp(parent, "oneagent-")
	if err != nil {
		return "", err
	}
	if err = existingPrivateDir(created); err != nil || !unixSocketPathFits(filepath.Join(created, strings.Repeat("a", 40)+".sock")) {
		_ = os.Remove(created)
		if err == nil {
			err = errors.New("控制 socket 路径超过系统限制")
		}
		return "", err
	}
	if err = writeSocketRoot(pointer, created); err != nil {
		_ = os.Remove(created)
		return "", err
	}
	return created, nil
}

// runtimeParent chooses where MkdirTemp creates the private socket directory.
// A private XDG_RUNTIME_DIR or the user temp directory wins when it is a real
// directory (or a symlink to one) and the worst-case socket path fits.
// macOS leaves XDG_RUNTIME_DIR unset and sets TMPDIR to /var/folders/.../T,
// which is private but longer than sockaddr_un.sun_path. /tmp on macOS is a
// symlink to the short sticky directory /private/tmp. Those candidates are
// tried next so the default environment can still start a terminal. None of
// the candidates is the predictable /tmp/oneagent-<uid> directory.
func runtimeParent() (string, error) {
	var last error
	seen := map[string]struct{}{}
	for _, candidate := range runtimeParentCandidates() {
		parent, err := usableRuntimeParent(candidate)
		if err != nil {
			last = err
			continue
		}
		if _, ok := seen[parent]; ok {
			continue
		}
		seen[parent] = struct{}{}
		if runtimeParentFits(parent) {
			return parent, nil
		}
		last = fmt.Errorf("运行时目录过长，放不下控制 socket: %s", parent)
	}
	if last == nil {
		last = errors.New("没有足够短的用户运行时目录存放控制 socket")
	}
	return "", last
}

func runtimeParentCandidates() []string {
	candidates := make([]string, 0, 5)
	if base := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(base) {
		candidates = append(candidates, base)
	}
	if tmp := strings.TrimSpace(os.TempDir()); tmp != "" {
		candidates = append(candidates, tmp)
	}
	candidates = append(candidates, "/tmp", "/private/tmp", "/var/tmp")
	return candidates
}

func usableRuntimeParent(path string) (string, error) {
	cleaned := filepath.Clean(path)
	if !filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("运行时目录无效: %s", path)
	}
	info, err := os.Lstat(cleaned)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(cleaned)
		if err != nil {
			return "", err
		}
		if err = tempParentOK(resolved); err != nil {
			return "", err
		}
		return resolved, nil
	}
	if err = tempParentOK(cleaned); err != nil {
		return "", err
	}
	return cleaned, nil
}

func tempParentOK(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("运行时目录无效: %s", path)
	}
	// A private directory needs no sticky bit. A directory other users can write
	// must be sticky so they cannot replace the MkdirTemp result.
	if info.Mode().Perm()&0022 == 0 {
		return existingPrivateDir(path)
	}
	if info.Mode()&os.ModeSticky == 0 {
		return fmt.Errorf("运行时目录可被其他用户写入且没有 sticky 位: %s", path)
	}
	return nil
}

func runtimeParentFits(parent string) bool {
	// MkdirTemp appends a decimal uint32, at most 10 digits, to this prefix.
	sample := filepath.Join(parent, "oneagent-"+strings.Repeat("0", 10), strings.Repeat("a", 40)+".sock")
	return unixSocketPathFits(sample)
}

func unixSocketPathFits(path string) bool {
	// sockaddr_un.sun_path includes the trailing NUL: 104 on darwin, 108 on linux.
	limit := 104
	if runtime.GOOS == "linux" {
		limit = 108
	}
	return len(path)+1 <= limit
}

func readSocketRoot(pointer string) (string, error) {
	info, err := os.Lstat(pointer)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
		return "", errors.New("socket 根记录无效")
	}
	data, err := os.ReadFile(pointer)
	if err != nil {
		return "", err
	}
	dir := strings.TrimSpace(string(data))
	if !filepath.IsAbs(dir) || strings.ContainsAny(dir, "\r\n\x00") {
		return "", errors.New("socket 根记录无效")
	}
	if err = existingPrivateDir(dir); err != nil {
		return "", err
	}
	if !unixSocketPathFits(filepath.Join(dir, strings.Repeat("a", 40)+".sock")) {
		return "", errors.New("控制 socket 路径超过系统限制")
	}
	return dir, nil
}

func writeSocketRoot(pointer, dir string) error {
	f, err := os.CreateTemp(filepath.Dir(pointer), ".socket-root-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = f.WriteString(dir + "\n"); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, pointer)
}

func connect(root, id string) (net.Conn, error) {
	path, err := socketPath(root, id)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("控制 socket 权限不安全")
	}
	return net.DialTimeout("unix", path, time.Second)
}
