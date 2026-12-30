package assistantprompts

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCatalog(t *testing.T) {
	options := New()
	if len(options) < 2 || options[0].Body != "" || options[0].Name != "" {
		t.Fatal("the first choice must allow a blank custom role")
	}
	seen := map[string]bool{}
	for i, item := range options {
		if strings.TrimSpace(item.Label) == "" || seen[item.Label] {
			t.Fatalf("empty or duplicate template label %q", item.Label)
		}
		seen[item.Label] = true
		if i == 0 {
			continue
		}
		if strings.TrimSpace(item.Name) == "" || utf8.RuneCountInString(item.Name) > 80 || strings.TrimSpace(item.Body) == "" || len(item.Body) > 16<<10 || strings.TrimSpace(item.Example) == "" {
			t.Errorf("%s must provide a valid name, role and example", item.Label)
		}
	}
}
