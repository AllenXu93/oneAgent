package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine/driver/message"
)

func TestDriverPromptRoundTrip(t *testing.T) {
	for _, id := range []string{"codex", "pi", "claude", "agy", "grok"} {
		t.Run(id, func(t *testing.T) {
			driver, err := Lookup(id)
			if err != nil {
				t.Fatal(err)
			}
			codec := driver.(MessageDriver).MessageCodec()
			files := []string{"/tmp/a b.txt", "/tmp/c.md"}
			for _, text := range []string{"提问", "", "/review fix", "$skill fix"} {
				native := codec.Encode(message.Prompt{Text: text, Files: files})
				if id == "codex" && text == "提问" && !strings.HasPrefix(native, "# Files mentioned by the user:") {
					t.Fatal(native)
				}
				if id != "codex" && !strings.Contains(native, `@"/tmp/a b.txt"`) {
					t.Fatal(native)
				}
				got := codec.Decode(native, false)
				if got.Text != text || !slices.Equal(got.Files, files) {
					t.Fatal(native, got)
				}
				if got := codec.Decode(MessageWithImages(native, []string{"/tmp/1.png", "/tmp/2.png"}), false); got.Text != text || !slices.Equal(got.Files, files) || !slices.Equal(got.Images, []string{"/tmp/1.png", "/tmp/2.png"}) {
					t.Fatal(got)
				}
			}
			d := SessionLink{Engine: id, ID: "abc:def", Machine: "mac A", Turn: "1+2"}
			uri := codec.FormatLink(d)
			if got, ok := ParseSessionLink(uri); !ok || got != d {
				t.Fatal(uri, got)
			}
		})
	}
}

func TestDriverPromptIsolation(t *testing.T) {
	for _, tc := range []struct{ id, raw, body, path string }{
		{"codex", "# Files mentioned by the user:\n\n## code: /tmp/src.go (lines 7-9)\n\n## My request for Codex:\n解释", "解释", "/tmp/src.go#L7-L9"},
		{"pi", "<file name=\"/tmp/text file.txt\">\ncontent\n</file>\n提问", "提问", "/tmp/text file.txt"},
		{"claude", "提问\n\n附件文件：\n- /tmp/foo", "提问", "/tmp/foo"},
	} {
		p := Messages(tc.id).Decode(tc.raw, false)
		if p.Text != tc.body || !slices.Equal(p.Files, []string{tc.path}) {
			t.Fatal(p)
		}
		if tc.id == "codex" && !strings.Contains(Messages(tc.id).Encode(p), "/tmp/src.go (lines 7-9)") {
			t.Fatal("lost line range", p)
		}
		if tc.id != "claude" && Messages("claude").Decode(tc.raw, false).Text != tc.raw {
			t.Fatal("wrong driver unwrapped", tc.raw)
		}
	}
	for _, text := range []string{"# Files mentioned by the user:\n## foo: /tmp/foo", "@someone", "@/tmp/foo and some words", "<file name=\"/tmp/a\">unfinished", "~~~\n@/tmp/foo\n~~~"} {
		for _, id := range []string{"codex", "pi"} {
			if p := Messages(id).Decode(text, false); p.Text != text || len(p.Files) != 0 {
				t.Fatal(p)
			}
		}
	}
	if link, ok := ParseSessionLink("antigravity://conversation/test"); !ok || link.Engine != "agy" {
		t.Fatal(link)
	}
}
