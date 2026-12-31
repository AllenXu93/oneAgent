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

func TestCodexQuestionReplies(t *testing.T) {
	const raw = `<send_user_message_question_reply>
[{"questionItemId":"[\"request_user_input_async\",\"call_abc\",0]","question":"第一行\n第二行？","answer":"先比较 \"A\" 和 B\n再决定"},{"questionItemId":"[\"request_user_input_async\",\"call_abc\",1]","question":"本地模型？","answer":"选装"}]
</send_user_message_question_reply>
`
	const want = "> 第一行\n> 第二行？\n\n先比较 \"A\" 和 B\n再决定\n\n> 本地模型？\n\n选装"
	codec := Messages("codex")
	for _, text := range []string{raw, strings.ReplaceAll(raw, `\"request_user_input_async\",\"call_abc\"`, `"request_user_input_async","call_abc"`)} {
		p := codec.Decode(text, false)
		if p.Text != want || codec.Encode(p) != text || Messages("claude").Encode(p) != want {
			t.Fatalf("reply round trip: %q => %q", text, p.Text)
		}
		p.Text = "改为 C"
		if codec.Encode(p) != p.Text {
			t.Fatal("edit restored the original reply")
		}
		original := []MessagePart{{Type: "text", Text: text}}
		body, _, _, parts := DecodePrompt("codex", "", original, nil)
		if body != want || parts[0].Text != want || original[0].Text != text {
			t.Fatal(body, parts)
		}
		if title := PromptTitle("codex", text); title != Title("先比较 \"A\" 和 B\n再决定") {
			t.Fatal(title)
		}
	}
	if got := Messages("claude").Decode(raw, false); got.Text != raw {
		t.Fatal(got)
	}
	for _, text := range []string{"这是示例\n" + raw, raw + "还有正文", strings.Split(raw, "</")[0],
		strings.Replace(raw, `"answer":"选装"`, `"answer":null`, 1),
		strings.Replace(raw, `"answer":"选装"`, `"answer":["x"]`, 1),
		strings.Replace(raw, `"answer":"选装"`, `"answer":"x"y"`, 1),
		strings.Replace(raw, `"questionItemId"`, `"other"`, 1),
	} {
		if p := codec.Decode(text, false); p.Text != text {
			t.Fatalf("changed partial or quoted reply: %q", p.Text)
		}
	}
}
