//go:build e2e

package main

// The automation plugin lets a shell drive the window (snapshot, click,
// screenshot) through the socket named by MYGO_AUTOMATION. Only e2e builds
// link it; a release never listens.
import _ "github.com/egoist/mygo/plugins/automation"
