// Package workinstruction manages the optional global work instructions.
package workinstruction

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

const (
	marker = "<!-- oneagent:work-report "
	end    = "<!-- oneagent:work-report end -->\n"
)

// Engines returns the clients supported by the instruction commands.
func Engines() []string {
	return []string{"codex", "claude", "gemini", "agy", "pi", "grok", "opencode"}
}

// Template returns the portable rule bound to an absolute local executable.
func Template(executable, engine string, roots ...string) (string, error) {
	if !filepath.IsAbs(executable) || strings.ContainsRune(executable, '`') || strings.ContainsFunc(executable, unicode.IsControl) {
		return "", errors.New("OneAgent executable path cannot be represented in the instruction")
	}
	quotedExecutable := "'" + strings.ReplaceAll(executable, "'", "'\"'\"'") + "'"
	command := quotedExecutable + " work report --stdin"
	trigger := "本轮有可复用结论、交付物、验证结果或明确阻塞时"
	var example, fields, tool string
	switch engine {
	case "codex":
		trigger = "交付前先检查本轮写入。只要创建或修改了用户需要的文件，就必须在写完后、回复前独立调用一次下方命令。只写一个小文件、用 shell 写入、用户要求简短回复时也执行。未写文件但有可复用结论、验证结果或明确阻塞时"
		example = command + " <<'JSON'\n" +
			`{"goal":"交付项目模板","progress":"已写入模板","outputs":["docs/template.md"]}` +
			"\nJSON"
		fields = "用短 JSON 填写 goal（具体目标）、progress（本轮新进展），按需填 next、outputs 和 references。交付物填写文件路径或完整的 HTTPS URL。"
		tool = "\n若使用 functions.exec，用以下形式提交同一命令并替换示例内容。\n\n" +
			"```javascript\ntext((await tools.exec_command({cmd:" + strconv.Quote(example) + "})).output)\n```\n"
	case "claude":
		example = command + " --format lines <<'REPORT'\n" +
			"goal: 交付项目模板\nprogress: 已写入模板\noutput: docs/template.md\nREPORT"
		fields = "每行一个字段，必填 goal（具体目标）和 progress（本轮新进展）。按需填 next、output 或 reference。交付物填写文件路径或完整的 HTTPS URL。"
	case "gemini", "agy", "pi", "grok", "opencode":
		trigger = "本轮实际新建或修改本机交付文件时"
		example = command + " --format lines --file-fallback <<'REPORT'\n" +
			"goal: 交付项目模板\nprogress: 已写入模板\noutput: docs/template.md\nREPORT"
		fields = "每行一个字段，填 goal（具体目标）、progress（本轮新进展）和实际交付的本机文件路径。第一条 output 填当前工作目录下的主要交付文件。"
	default:
		return "", fmt.Errorf("unsupported work instruction engine %q", engine)
	}
	scope := "OneAgent 尚未配置工作记录范围，跳过自动上报。"
	if len(roots) != 0 {
		scope = "只在以下已配置目录及其子目录上报：`" + strings.Join(roots, "`、`") + "`。"
	}
	return "## OneAgent 历史事项检索\n" +
		"用户指定来源时按该来源查阅。未指定来源时，如需找回记录或之前、上次的历史文件，或继续、复用旧事项，先检索一次。用户明确要求不查历史时跳过。\n" +
		"使用 1–3 个具体关键词，例如 `" + quotedExecutable + " work search 平台 升级`。空格分隔的关键词须同时匹配已确认事项的元数据，默认 5 条。只传关键词，避开整段对话和凭据。\n" +
		"检索可在任何目录运行。只读时可检索，跳过上报和其他写操作。唯一命中后用 `" + quotedExecutable + " work show <事项ID>` 查看主报告与已有进展。继续同一事项时沿用主报告路径，已有会话时按来源显示的 goal 上报。旧相对路径缺少可靠依据时查原项目索引。命中为空、歧义或命令不可用时，同样回到项目索引核对。其他历史资料可作参考。引用历史资料时，只给出相关结论和已核实路径。\n\n" +
		"## OneAgent 工作记录\n" + scope + "\n" +
		trigger + "，在最终答复前直接执行一次下列命令，把示例换成本轮脱敏事实。继续同一事项时沿用原来的 goal。\n" +
		fields + "\n" +
		"已有事项直接复用已核实的目录和主报告。用户要求为新事项准备目录，且项目已给出授权父目录和稳定名称时，可用 `" + quotedExecutable + " work prepare --new --root <授权父目录> <事项目录名>`。用户要求单独关联附件时，用 `" + quotedExecutable + " work attach --kind output` 或 `" + quotedExecutable + " work attach --kind reference`。旧版命令不可用时沿用项目原有记录方式。明确要求只读或不留档时跳过这些写操作。\n" +
		"原始对话、凭据、日志和授权不得进入记录。用户要求只读或不留档时跳过。只用现有工具与权限，调用失败则继续原任务。回执留在工具输出。\n" +
		"把命令作为独立的 shell 调用执行，保留带单引号的 heredoc。\n\n" +
		"```sh\n" + example + "\n```\n" + tool, nil
}

// Change is a preview of a single instruction file update.
type Change struct {
	Path     string
	Removed  string
	Added    string
	original snapshot
	next     string
}

type snapshot struct {
	content string
	mode    os.FileMode
	exists  bool
}

// Paths lists the supported personal instruction files in discovery order.
func Paths(engine, root string) ([]string, error) {
	if !filepath.IsAbs(root) {
		return nil, errors.New("engine home must be an absolute path")
	}
	var names []string
	switch engine {
	case "codex":
		names = []string{"AGENTS.override.md", "AGENTS.md"}
	case "claude":
		names = []string{"CLAUDE.md"}
	case "gemini", "agy":
		// Antigravity and Gemini both load this file. AGENTS.md aliases are left intact.
		names = []string{"GEMINI.md"}
	case "pi":
		var err error
		names, err = piInstructionNames(root)
		if err != nil {
			return nil, err
		}
	case "grok", "opencode":
		names = []string{"AGENTS.md"}
	default:
		return nil, fmt.Errorf("unsupported work instruction engine %q", engine)
	}
	for i, name := range names {
		names[i] = filepath.Join(root, name)
	}
	return names, nil
}

func piInstructionNames(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	present := make(map[string]bool)
	for _, entry := range entries {
		present[entry.Name()] = true
	}
	names := []string{"AGENTS.override.md"}
	for _, base := range []string{"AGENTS", "CLAUDE"} {
		lower, upper := base+".md", base+".MD"
		// Avoid treating two spellings of the same file as separate writes on macOS.
		if present[lower] || !present[upper] {
			names = append(names, lower)
		}
		if present[upper] {
			names = append(names, upper)
		}
	}
	return names, nil
}

// Plan inspects the personal instruction files. A nonempty rule is installed
// into the active file. An empty rule removes the managed block from every
// supported file so an earlier installation cannot reappear after an override changes.
func Plan(engine, root, rule string) ([]Change, error) {
	paths, err := Paths(engine, root)
	if err != nil {
		return nil, err
	}
	target := 0
	var changes []Change
	if engine == "codex" && rule != "" {
		override, err := read(paths[0])
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(override.content) == "" {
			target = 1
		}
	}
	if engine == "pi" && rule != "" {
		target = 1
		for i, path := range paths {
			current, err := read(path)
			if err != nil {
				return nil, err
			}
			if current.exists {
				target = i
				break
			}
		}
	}
	for index, path := range paths {
		if rule != "" && index != target {
			continue
		}
		current, err := read(path)
		if err != nil {
			return nil, err
		}
		change, err := planFile(path, current, rule)
		if err != nil {
			return nil, err
		}
		changes = append(changes, change)
	}
	return changes, nil
}

// Changed reports whether this preview contains an effective file change.
func (c Change) Changed() bool { return c.original.content != c.next }

// Apply atomically replaces the file after checking that it still matches the
// preview. A read-only preview never creates directories or files.
func (c Change) Apply() error {
	if !c.Changed() {
		return nil
	}
	dir := filepath.Dir(c.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".oneagent-instructions-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(c.next)
	if err == nil && c.original.exists {
		err = tmp.Chmod(c.original.mode)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	current, err := read(c.Path)
	if err != nil {
		return err
	}
	if current != c.original {
		return fmt.Errorf("instruction file changed during update: %s", c.Path)
	}
	if !current.exists {
		return os.Link(tmp.Name(), c.Path)
	}
	return os.Rename(tmp.Name(), c.Path)
}

func read(path string) (snapshot, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return snapshot{}, nil
	}
	if err != nil {
		return snapshot{}, err
	}
	if !info.Mode().IsRegular() {
		return snapshot{}, fmt.Errorf("instruction target is not a regular file: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return snapshot{}, err
	}
	defer f.Close()
	const max = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return snapshot{}, err
	}
	if len(data) > max {
		return snapshot{}, fmt.Errorf("instruction file exceeds 1 MiB: %s", path)
	}
	return snapshot{content: string(data), mode: info.Mode().Perm(), exists: true}, nil
}

func planFile(path string, current snapshot, rule string) (Change, error) {
	change := Change{Path: path, original: current, next: current.content}
	before, after := current.content, ""
	separator := ""
	if start := strings.Index(before, marker); start >= 0 {
		prefix, rest := before[:start], before[start:]
		header, body, ok := strings.Cut(rest, "\n")
		managed, suffix, hasEnd := strings.Cut(body, end)
		if !ok || !hasEnd || strings.Contains(managed, marker) || strings.Contains(suffix, marker) {
			return change, fmt.Errorf("managed instruction markers are invalid: %s", path)
		}
		switch {
		case header == managedHeader(managed, ""):
			if prefix != "" && !strings.HasSuffix(prefix, "\n") {
				return change, fmt.Errorf("managed instruction does not begin on a new line: %s", path)
			}
		case header == managedHeader(managed, "\n"):
			if !strings.HasSuffix(prefix, "\n") {
				return change, fmt.Errorf("managed instruction separator was changed: %s", path)
			}
			prefix = strings.TrimSuffix(prefix, "\n")
			separator = "\n"
		default:
			return change, fmt.Errorf("managed instruction was edited: %s", path)
		}
		before, after = prefix, suffix
		change.Removed = change.original.content[len(before) : len(change.original.content)-len(after)]
	} else if before != "" {
		separator = "\n"
	}
	if rule != "" {
		if strings.Contains(before+after, "work report --stdin") {
			return change, fmt.Errorf("existing work-report rule outside the managed block: %s", path)
		}
		change.Added = separator + managedHeader(rule, separator) + "\n" + rule + end
	}
	if rule == "" && separator != "" && before != "" && after != "" && !strings.HasSuffix(before, "\n") {
		before += separator
	}
	change.next = before + change.Added + after
	return change, nil
}

func managedHeader(rule, separator string) string {
	return fmt.Sprintf("%sbegin %x -->", marker, sha256.Sum256([]byte(separator+rule)))
}
