// Package testwait shortens waits that exist to be patient with a real host.
//
// A daemon, a CLI command and an engine driver poll and retry at intervals meant
// for a machine that answers in seconds. A test drives the same code with a fake
// CLI and a local store that answer at once, where every one of those intervals
// is latency the suite pays for nothing. Production binaries keep the written
// value: the cap applies only while the process is a test binary.
package testwait

import (
	"testing"
	"time"
)

// cap is the longest a patient wait may be under test.
const cap = 5 * time.Millisecond

// Period returns d, or cap while this process is a test binary.
func Period(d time.Duration) time.Duration {
	if testing.Testing() && d > cap {
		return cap
	}
	return d
}

// Budget lengthens a timeout meant for a CLI that answers at once. A test binary
// shares the machine with the other packages' test binaries and often runs under
// the race detector, where starting a process can take seconds; a probe that is
// slow for that reason must not look like a broken CLI. Production binaries keep
// the written value.
func Budget(d time.Duration) time.Duration {
	if testing.Testing() {
		return d * 10
	}
	return d
}
