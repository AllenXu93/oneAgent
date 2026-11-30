//go:build darwin

package cli

import (
	"strings"
	"testing"
)

// The plist is XML, so an argument with a path like a&b must be escaped or
// launchd rejects the whole file.
func TestLaunchdPlistEscapesTheProgram(t *testing.T) {
	plist, err := launchdPlist([]string{"/opt/a&b/oneagent", "daemon", "--state-dir", "/tmp/<state>"}, "/tmp/log")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<string>/opt/a&amp;b/oneagent</string>",
		"<string>/tmp/&lt;state&gt;</string>",
		"<string>" + launchdLabel + "</string>",
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist is missing %q:\n%s", want, plist)
		}
	}
}
