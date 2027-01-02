package acp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPermissionWrite(t *testing.T) {
	const path = "/repo/site/article.md"
	content := strings.Repeat("正文\n> 细节\n", 500)
	raw, _ := json.Marshal(map[string]any{
		"sessionId": "owned",
		"toolCall": map[string]any{"kind": "edit", "title": "File site/article.md", "locations": []map[string]string{{"path": path}},
			"rawInput": map[string]any{"Path": path, "Overwrite": true, "Content": content}},
		"options": []map[string]string{{"optionId": "once", "kind": "allow_once"}, {"optionId": "always", "kind": "allow_always"}},
	})
	r, ok := Permission(raw, "owned")
	if !ok || r.Write == nil || !r.Write.Overwrite || r.Write.Path != path || r.Reason != path || r.Command != content || strings.Join(r.Decisions, ",") != "accept,decline" {
		t.Fatal("incorrect write details or choices")
	}
	for _, extra := range []string{`"Path":"/different"`, `"Path":"/repo/site/article.md","extra":true`, `"Path":"/repo/site/article.md","Content":null`} {
		input := `{"sessionId":"owned","toolCall":{"kind":"edit","locations":[{"path":"/repo/site/article.md"}],"rawInput":{"Content":"value","Overwrite":false,` + extra + `}}}`
		r, ok := Permission([]byte(input), "owned")
		if !ok || r.Write != nil || !strings.Contains(r.Command, extra) {
			t.Fatalf("ambiguous edit hidden: %v", extra)
		}
	}
}
