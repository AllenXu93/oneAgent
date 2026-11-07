//go:build darwin || linux

package session

import (
	"context"
	"fmt"
	"os"
)

// WorkerArg marks a process started to run a session's worker.
const WorkerArg = "__oneagent-worker"

// ServeWorkerIfRequested runs this process as a session worker when it was started as
// one, and returns at once otherwise. A host calls it first in main, before parsing its
// own arguments: serving the worker exits the process when it is done.
//
// This file is the library's one entry point: it reads the process arguments and exits,
// which the rest of session never does. It has to sit in this package because the
// worker re-executes the host's own binary, so the host's main is the only place that
// can hand the process over.
func ServeWorkerIfRequested() {
	if len(os.Args) < 2 || os.Args[1] != WorkerArg {
		return
	}
	state, id := "", ""
	args := os.Args[2:]
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--state-dir":
			if i+1 < len(args) {
				state = args[i+1]
				i++
			}
		default:
			if id == "" {
				id = args[i]
			}
		}
	}
	if state == "" || id == "" {
		fmt.Fprintln(os.Stderr, "oneagent worker: --state-dir and a session ID are required")
		os.Exit(2)
	}
	if err := ServeWorker(context.Background(), WorkerParams{StateDir: state, ID: id, Log: os.Stderr}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}
