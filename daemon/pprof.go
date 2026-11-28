//go:build darwin || linux

package daemon

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"time"
)

// startProfiling serves Go's profiles on a loopback address when
// ONEAGENT_PPROF is set, for example ONEAGENT_PPROF=127.0.0.1:6060. It is off
// unless asked for: the daemon starts one for the host, and a debug endpoint
// must not be reachable from another machine by accident.
func startProfiling(log io.Writer) {
	addr := os.Getenv("ONEAGENT_PPROF")
	if addr == "" {
		return
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(log, "pprof: ignoring ONEAGENT_PPROF:", err)
		return
	}
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		fmt.Fprintln(log, "pprof: ONEAGENT_PPROF must listen on loopback, not", host)
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Fprintln(log, "pprof:", err)
		}
	}()
}
