//go:build windows

package engine

import (
	"errors"
	"fmt"
	"os/exec"
)

// Windows has attached mode only, so there is nothing to take over: no process is ever
// recorded, and these exist for the code that is shared with managed mode.

func procInfo(int) (started string, alive bool) { return "", false }

// Kill does nothing, since a Proc is never recorded on Windows.
func (p Proc) Kill() {}

func setProcessGroup(*exec.Cmd) {}

// A console CLI has no window to receive a polite close, so ending it is always forced.
func signalTerm(pid int) { signalKill(pid) }

func signalKill(pid int) { _ = exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprint(pid)).Run() }

// killLeftovers does nothing: the PID of a finished process may already be reused, and
// Windows has no process group that outlives its leader.
func killLeftovers(int) {}

func makeFIFO(string) error { return errors.New("FIFO is not supported on Windows") }
