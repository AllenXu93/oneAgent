package gatewaytoken

import "testing"

func TestDeviceSecrets(t *testing.T) {
	for _, value := range []string{"", " ", "...", "change-me", "CHANGE-ME-TOO", "<device-token>", "change-me-three", "use-a-separate-token", "value\n"} {
		if Valid(value) {
			t.Errorf("accepted sample or malformed credential %q", value)
		}
	}
	a, b := Generate(), Generate()
	if !Valid(a) || !Valid(b) || len(a) < 52 || a == b {
		t.Fatal("invalid generated device secret")
	}
}
