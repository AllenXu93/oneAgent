package resources

import "testing"

func TestEngineIcons(t *testing.T) {
	for _, id := range []string{"claude", "codex", "agy", "pi", "grok"} {
		icon := EngineIcon(id)
		if icon == nil {
			t.Fatalf("%s icon missing", id)
		}
		image := icon.Image(32, 32, nil)
		ink := 0
		for i := 3; i < len(image.Pix); i += 4 {
			if image.Pix[i] > 0 {
				ink++
			}
		}
		if ink < 100 || ink > 900 {
			t.Errorf("%s mark has %d visible pixels", id, ink)
		}
	}
}
