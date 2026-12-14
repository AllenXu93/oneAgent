package workinstruction

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkTemplateProvidesReadOnlyHistorySearchForEveryEngine(t *testing.T) {
	for _, engine := range Engines() {
		t.Run(engine, func(t *testing.T) {
			for _, roots := range [][]string{nil, {"~/Projects"}} {
				rule, err := Template("/path with spaces/One's Agent", engine, roots...)
				if err != nil {
					t.Fatal(err)
				}
				search, report, found := strings.Cut(rule, "## OneAgent 工作记录\n")
				if !found || !strings.Contains(report, "work report --stdin") {
					t.Fatal("template lost the existing report section")
				}
				for _, phrase := range []string{
					`'/path with spaces/One'"'"'s Agent' work search`, "未指定来源", "之前", "上次", "继续、复用旧事项", "历史文件", "找回记录",
					"1–3 个", "同时匹配", "默认 5 条", "凭据", "核对", "参考", "原项目索引",
					"只读时可检索，跳过上报", "可在任何目录", "work show <事项ID>", "不查历史时跳过", "引用历史资料时，只给出相关结论和已核实路径",
				} {
					if !strings.Contains(search, phrase) {
						t.Errorf("history search rule is missing %q", phrase)
					}
				}
				for _, command := range []string{"work prepare --new --root", "work attach --kind output", "work attach --kind reference"} {
					if !strings.Contains(report, `'/path with spaces/One'"'"'s Agent' `+command) {
						t.Errorf("work writing rule is missing %q", command)
					}
				}
				if strings.Contains(search, "~/Projects") || strings.Contains(report, "work search") {
					t.Fatal("report scope and history search should apply independently")
				}
			}
		})
	}
}

func TestWorkInstallRemovePreservesOutsideContent(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "AGENTS.md")
	const original = "personal rule\r\nwith CRLF and no trailing newline"
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	readFile := func() string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write(original)
	rule, err := Template("/path with spaces/One's Agent", "codex")
	if err != nil || !strings.Contains(rule, `'/path with spaces/One'"'"'s Agent' work report --stdin`) {
		t.Fatalf("template path quoting = %q, %v", rule, err)
	}

	apply := func(rule string) {
		t.Helper()
		changes, err := Plan("codex", root, rule)
		if err != nil {
			t.Fatal(err)
		}
		for _, change := range changes {
			if err := change.Apply(); err != nil {
				t.Fatal(err)
			}
		}
	}

	apply(rule)
	write(readFile() + "manually added rule\n")
	apply("")
	if got := readFile(); got != original+"\nmanually added rule\n" {
		t.Fatalf("removing the block affected personal content: %q", got)
	}
}

func TestWorkUpdateRejectsStalePreviewAndSymlink(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "CLAUDE.md")
	rule, err := Template("/bin/oneagent", "claude")
	if err != nil {
		t.Fatal(err)
	}
	changes, err := Plan("claude", root, rule)
	if err != nil {
		t.Fatal(err)
	}
	const personal = "concurrent personal instruction"
	if err := os.WriteFile(path, []byte(personal), 0600); err != nil {
		t.Fatal(err)
	}
	if err := changes[0].Apply(); err == nil {
		t.Fatal("stale plan overwrote the file")
	}
	alternate := filepath.Join(root, "personal.instructions")
	if err := os.Rename(path, alternate); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(alternate, path); err != nil {
		t.Fatal(err)
	}
	if _, err := Plan("claude", root, rule); err == nil {
		t.Fatal("an instruction symlink was accepted for rewriting")
	}
	data, err := os.ReadFile(alternate)
	if err != nil || string(data) != personal {
		t.Fatalf("manual file = %q, %v", data, err)
	}
}

func TestGeminiAndAgyShareOneManagedInstruction(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "GEMINI.md")
	const personal = "Hand-written rule without a trailing newline"
	if err := os.WriteFile(path, []byte(personal), 0600); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(root, "config")
	if err := os.Mkdir(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{filepath.Join(root, "AGENTS.md"): "GEMINI.md", filepath.Join(configDir, "AGENTS.md"): path}
	for link, target := range links {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, engine := range []string{"gemini", "agy"} {
		rule, err := Template("/bin/oneagent", engine)
		if err != nil {
			t.Fatal(err)
		}
		changes, err := Plan(engine, root, rule)
		if err != nil || len(changes) != 1 || changes[0].Path != path || changes[0].Changed() != (engine == "gemini") {
			t.Fatalf("%s plan did not use one shared rule: %v", engine, err)
		}
		if err := changes[0].Apply(); err != nil {
			t.Fatal(err)
		}
	}
	changes, err := Plan("agy", root, "")
	if err != nil || len(changes) != 1 || !changes[0].Changed() {
		t.Fatalf("agy removal did not find the Gemini-managed rule: %v", err)
	}
	if err := changes[0].Apply(); err != nil {
		t.Fatal(err)
	}
	for link, target := range links {
		if got, err := os.Readlink(link); err != nil || got != target {
			t.Fatalf("rule alias = %q, %v; want %q", got, err, target)
		}
		if got, err := os.ReadFile(link); err != nil || string(got) != personal {
			t.Fatalf("hand-written content at %s = %q, %v", link, got, err)
		}
	}
}

func TestPiKeepsItsExistingInstructionFallback(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "CLAUDE.MD")
	const personal = "Existing Pi instruction"
	if err := os.WriteFile(path, []byte(personal), 0600); err != nil {
		t.Fatal(err)
	}
	rule, err := Template("/bin/oneagent", "pi")
	if err != nil {
		t.Fatal(err)
	}
	changes, err := Plan("pi", root, rule)
	if err != nil || len(changes) != 1 || changes[0].Path != path {
		t.Fatalf("Pi should keep using %s: %v", path, err)
	}
	if err := changes[0].Apply(); err != nil {
		t.Fatal(err)
	}
	changes, err = Plan("pi", root, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range changes {
		if err := change.Apply(); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != personal {
		t.Fatalf("Pi fallback content = %q, %v", got, err)
	}
}
