//go:build darwin || linux

package memory

import (
	"context"
	_ "embed"
	"errors"
	"slices"
	"strings"
	"time"
)

//go:embed SKILL.md
var skill string

func (s Store) Learn(ctx context.Context, key, text, session, turn string) (Book, error) {
	if session == "" || turn == "" || !strings.HasPrefix(turn, "turn_") {
		return Book{}, errors.New("请在 oneAgent 托管轮次中使用 learn")
	}
	if stripNoise(text) == "" {
		return Book{}, errors.New("跳过问候、简单确认和用量查询")
	}
	if privateText.MatchString(text + " " + key) {
		return Book{}, errors.New("跳过敏感内容")
	}
	return s.update(ctx, func(b *Book) error {
		if !b.Enabled || !b.Settings().InjectSkill {
			return errors.New("此项目未开启记忆 Skill")
		}
		for _, n := range b.Notes {
			if n.Key == key && (n.Pinned || n.SourceTurn == "") {
				return errors.New("不能覆盖手动或置顶记忆")
			}
			if n.Key != key && !n.Dormant && normalized(n.Text) == normalized(text) {
				return nil
			}
		}
		if len(b.Notes) >= maxNotes-16 && !slices.ContainsFunc(b.Notes, func(n Note) bool { return n.Key == key }) {
			i := slices.IndexFunc(b.Notes, func(n Note) bool { return n.Dormant && !n.Pinned && n.SourceTurn != "" })
			if i < 0 {
				return errors.New("自动记忆已满")
			}
			b.Notes = slices.Delete(b.Notes, i, i+1)
		}
		b.put(key, text, false)
		b.Notes[0].SourceTurn = turn
		b.Notes[0].SourceSession = session
		b.LastProcessed = time.Now().UTC()
		return nil
	})
}
