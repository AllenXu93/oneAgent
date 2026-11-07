package clis

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// The limits Senate applies to what it reads from a CLI's skill directories. They keep
// a machine report bounded even when someone points a skill root at a large tree.
const (
	maxSkills      = 100
	maxSkillBytes  = 64 * 1024
	maxSkillsTotal = 2 * 1024 * 1024
)

// SkillsParams names a CLI by its engine ID. Home is the home directory whose skill
// directories are scanned, and Env is the environment the CLI would see; both are
// optional, with os.UserHomeDir() and this process's environment as the defaults.
type SkillsParams struct {
	Name string
	Home string
	Env  []string
}

// Skills reads the skills a CLI can discover from its user directories. A driver that
// declares no skill roots has none. Unreadable files are skipped, not reported.
func Skills(ctx context.Context, p SkillsParams) ([]store.Skill, error) {
	driver, err := engine.Lookup(p.Name)
	if err != nil {
		return nil, err
	}
	lister, ok := driver.(engine.SkillLister)
	if !ok {
		return []store.Skill{}, nil
	}
	home := p.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return scanSkills(ctx, lister.SkillDirs(home)), nil
}

// scanSkills reads one SKILL.md from each valid, uniquely named directory under roots,
// in root order. Later roots do not replace a name an earlier root supplied.
func scanSkills(ctx context.Context, roots []string) []store.Skill {
	out := make([]store.Skill, 0)
	seen := map[string]bool{}
	total := 0
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if len(out) >= maxSkills {
				break
			}
			if ctx.Err() != nil {
				return out
			}
			name := entry.Name()
			if !validSkillName(name) || seen[name] {
				continue
			}
			path := filepath.Join(root, name, "SKILL.md")
			info, err := os.Stat(path)
			if err != nil || info.IsDir() || info.Size() > maxSkillBytes {
				continue
			}
			body, err := os.ReadFile(path)
			if err != nil || len(body) == 0 || len(body) > maxSkillBytes || total+len(body) > maxSkillsTotal {
				continue
			}
			total += len(body)
			seen[name] = true
			out = append(out, store.Skill{Name: name, Description: skillDescription(string(body)), Body: string(body), Path: path})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// validSkillName is the naming rule Senate uses: lowercase letters, digits and dashes,
// at most 64 of them, and no dash at either end.
func validSkillName(name string) bool {
	if name == "" || len(name) > 64 || name[0] == '-' || name[len(name)-1] == '-' {
		return false
	}
	for _, c := range name {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// skillDescription reads description from a SKILL.md's YAML frontmatter, the way
// Senate's catalog did. It is one line, quotes stripped; a file without frontmatter or
// without the key has no description.
func skillDescription(body string) string {
	if !strings.HasPrefix(body, "---\n") {
		return ""
	}
	for _, line := range strings.Split(body[4:], "\n") {
		if strings.TrimSpace(line) == "---" {
			break
		}
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "description:"); ok {
			return strings.Trim(strings.TrimSpace(value), `"'`)
		}
	}
	return ""
}
