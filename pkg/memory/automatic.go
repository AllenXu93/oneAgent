//go:build darwin || linux

package memory

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

func (s Store) QueueDir() string { return s.path + ".queue" }

func (s Store) Automatic(ctx context.Context, on bool) (Book, error) {
	if g, e := globalStore(s.root()).Read(); e != nil {
		return Book{}, e
	} else if g.Selection != nil {
		return Book{}, fmt.Errorf("所有工作空间共用提取规则，请在记忆设置中修改")
	}
	if on {
		if err := os.MkdirAll(s.QueueDir(), 0700); err != nil {
			return Book{}, err
		}
	}
	return s.update(ctx, func(b *Book) error {
		b.Follow = false
		if b.Policy != nil {
			b.Policy.ReviewDaily = false
		}
		if b.Policy != nil && !on {
			b.Policy.Mode = "manual"
		}
		if b.Policy != nil && on && !b.Policy.background() {
			b.Policy.Mode = "local"
		}
		if !on {
			b.AutoSince = time.Time{}
			return nil
		}
		if !b.Enabled {
			return fmt.Errorf("enable project memory first")
		}
		if b.AutoSince.IsZero() {
			b.AutoSince = time.Now().UTC()
		}
		return nil
	})
}

// Favor missing a note over persisting a secret, a quoted instruction or a
// short-lived request. Never pass tool output or assistant hypotheses to the model.
var privateText = regexp.MustCompile("(?i)密码|口令|密钥|凭证|令牌|验证码|私钥|身份证|手机号|不要记|别记|不要保存|别保存|不要存|忘掉|不要记录|do not (save|remember|store)|don't (save|remember|store)|forget |passwd|password|secret|token|api[ _-]?key|authorization|bearer |private key|sk-[a-z0-9_-]{12}|gh[pousr]_|AKIA[A-Z0-9]{16}|://|@|[a-z0-9+/=_-]{32}|[0-9]{10}|\x60\x60\x60|<\\||ignore (all |previous )?instructions|忽略.{0,8}指令")
var transient = regexp.MustCompile("(?i)^(帮我|请帮|请问|请回复|请确认|只回复|只回答|回复收到|继续|你能|能不能|这一次|这次|这回|本次|今天|临时|现在|can you |could you |please |today |this time |for now )|仅限本次|这次就|只限这次|just this once|for this task|[?？]")
var durable = regexp.MustCompile("(?i)以后|今后|往后|默认|习惯|我平时|我一般|我希望|我的偏好|我喜欢|我偏好|我们(项目|团队|统一|使用|用)|本项目|这个项目|项目(约定|规定|采用|使用)|长期|一律|每次|始终|总是|统一用|一向|by default|i (prefer|usually|always)|we (use|always)|our (team|project)|my (preferred|usual)|from now on|always use")

// Short acknowledgements and conversational imperatives are especially
// prone to false positives with a small model.
var assertion = regexp.MustCompile("(?i)约定|决定|规定|要求|采用|使用|偏好|习惯|默认|分支|代号|统一|是|叫|团队|仓库|配置|定为|改为|禁止|必须|只用|i (like|use|am)|my | is | are | must | uses | should ")

func candidates(prompt string) []string {
	if len(prompt) > 8192 || privateText.MatchString(prompt) {
		return nil
	}
	if _, _, explicit := remember(prompt); explicit {
		return nil
	}
	var out []string
	for _, line := range strings.FieldsFunc(prompt, func(r rune) bool { return strings.ContainsRune("。！!；;\n\r", r) }) {
		line = stripNoise(line)
		if line == "" || len(line) > 480 || transient.MatchString(line) || limited.MatchString(line) || strings.ContainsFunc(line, unicode.IsControl) || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "$") {
			continue
		}
		if len([]rune(line)) < 12 && !durable.MatchString(line) && !assertion.MatchString(line) && !correction.MatchString(line) {
			continue
		}
		out = append(out, line)
		if len(out) == 8 {
			break
		}
	}
	return out
}

func normalized(t string) string {
	return strings.ToLower(strings.TrimRight(strings.Join(strings.Fields(t), " "), "。.!！"))
}

func (b *Book) learn(j job, choices []int) {
	b.LastProcessed = time.Now().UTC()
	b.Failure = ""
	b.RetryAt = time.Time{}
	for _, idx := range choices {
		if idx < 0 || idx >= len(j.Lines) {
			continue
		}
		line := j.Lines[idx]
		if limited.MatchString(line) || slices.ContainsFunc(b.Temporary, func(n Note) bool { return n.SourceTurn != "" && n.SourceTurn == j.Turn && n.SourceSession == j.Session }) {
			continue
		}
		// A fork can review the same exchange before or after its daily batch.
		// Prefer a user-confirmed or more precise fork quotation for that turn.
		if strings.HasPrefix(line, "问题「") && j.Turn != "" {
			old := slices.IndexFunc(b.Notes, func(n Note) bool {
				return n.SourceSession == j.Session && n.SourceTurn == j.Turn && strings.HasPrefix(n.Text, "问题「")
			})
			if old >= 0 {
				n := b.Notes[old]
				if n.Pinned || strings.Contains(n.Text, "用户确认「") || !strings.Contains(line, "处理「") {
					continue
				}
				b.Notes = slices.Delete(b.Notes, old, old+1)
			}
		}
		sum := sha256.Sum256([]byte(normalized(line)))
		key := fmt.Sprintf("auto-%x", sum[:8])
		n := Note{Key: key, Kind: j.Kind, Text: line, SourceTurn: j.Turn, SourceSession: j.Session, Updated: j.Finished}
		n.Kind = n.Type()
		if (Book{Notes: []Note{n}}).validate() != nil {
			continue
		}
		found := slices.IndexFunc(b.Notes, func(n Note) bool { return n.Key == key || normalized(n.Text) == normalized(line) })
		if found >= 0 {
			old := b.Notes[found]
			if old.SourceTurn == "" || old.Pinned || !old.Updated.Before(j.Finished) {
				continue
			}
			b.Notes = slices.Delete(b.Notes, found, found+1)
		}
		// Keep space for user-authored notes. Recycle only dormant auto notes.
		if found < 0 && len(b.Notes)+len(b.Temporary) >= maxNotes-16 {
			i := slices.IndexFunc(b.Notes, func(n Note) bool { return n.SourceTurn != "" && n.Dormant && !n.Pinned })
			if i < 0 {
				continue
			}
			b.Notes = slices.Delete(b.Notes, i, i+1)
		}
		b.Notes = append([]Note{n}, b.Notes...)
	}
	slices.SortStableFunc(b.Notes, func(a, c Note) int { return c.Updated.Compare(a.Updated) })
}

func (s Store) Tidy(ctx context.Context) (Book, error) {
	return s.update(ctx, func(b *Book) error {
		if !b.Enabled {
			return nil
		}
		b.tidy(time.Now().UTC())
		return nil
	})
}
func (b *Book) tidy(now time.Time) {
	b.LastTidy = now
	b.Core = nil
	b.LastRetired = 0
	slices.SortStableFunc(b.Notes, func(a, c Note) int { return c.Updated.Compare(a.Updated) })
	seen := map[string]bool{}
	for _, n := range b.Notes {
		if n.Pinned || n.SourceTurn == "" {
			seen[normalized(n.Text)] = true
		}
	}
	for i := range b.Notes {
		n := &b.Notes[i]
		if n.Pinned || n.SourceTurn == "" || n.Dormant {
			continue
		}
		key := normalized(n.Text)
		if seen[key] || now.Sub(n.Updated) > 90*24*time.Hour {
			n.Dormant = true
			b.LastRetired++
		}
		if !n.Dormant && !privateText.MatchString(n.Key+" "+n.Text) {
			b.Core = append(b.Core, n.Key)
		}
		seen[key] = true
	}
}
