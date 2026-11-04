//go:build !windows

package engine

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

func procInfo(pid int) (started string, alive bool) {
	cmd := exec.Command("ps", "-o", "stat=", "-o", "lstart=", "-p", fmt.Sprint(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return "", false
	}
	return strings.Join(fields[1:], " "), !strings.HasPrefix(fields[0], "Z")
}

// Kill ends the process group of a process this worker does not own. It does nothing
// when the process is already gone, because the group ID may belong to someone else.
func (p Proc) Kill() {
	if !p.Alive() {
		return
	}
	_ = syscall.Kill(-p.PID, syscall.SIGTERM)
	deadline := time.Now().Add(termGrace)
	for time.Now().Before(deadline) {
		if !p.Alive() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = syscall.Kill(-p.PID, syscall.SIGKILL)
}

func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func signalTerm(pid int) { _ = syscall.Kill(-pid, syscall.SIGTERM) }

func signalKill(pid int) { _ = syscall.Kill(-pid, syscall.SIGKILL) }

// killLeftovers ends what a finished CLI left running in its group.
func killLeftovers(pid int) { _ = syscall.Kill(-pid, syscall.SIGKILL) }

func makeFIFO(path string) error { return syscall.Mkfifo(path, 0600) }
