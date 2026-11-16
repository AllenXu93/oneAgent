package resources

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestEngineIconsTrimTheirMargins: app icons arrive with a transparent frame
// and a drop shadow around their tile. Left in, the avatar's rounded box shows
// as a border with the mark floating inside it.
func TestEngineIconsTrimTheirMargins(t *testing.T) {
	for _, id := range []string{"claude", "codex", "agy"} {
		src := EngineIcon(id)
		if src == nil {
			t.Fatalf("%s icon missing", id)
		}
		if w, h := ui.ImageSize(src); w >= 256 || h >= 256 {
			t.Fatalf("%s icon still has its margin: %vx%v", id, w, h)
		}
	}
	if EngineIcon("pi") == nil {
		t.Fatal("pi icon missing")
	}
}
