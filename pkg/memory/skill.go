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
	return s.LearnNote(ctx, Note{Key: key, Text: text}, session, turn)
}

func (s Store) LearnNote(ctx context.Context, input Note, session, turn string) (Book, error) {
	key, text := input.Key, input.Text
	if session == "" || turn == "" || !strings.HasPrefix(turn, "turn_") {
		return Book{}, errors.New("请在 oneAgent 托管轮次中使用 learn")
	}
	if stripNoise(text) == "" {
		return Book{}, errors.New("跳过问候、简单确认和用量查询")
	}
	if privateText.MatchString(text + " " + key) {
		return Book{}, errors.New("跳过敏感内容")
	}
	if !input.Temporary() {
		until, err := statedDeadline(text, time.Now())
		if err != nil {
			return Book{}, err
		}
		input.ExpiresAt = until
	}
	return s.update(ctx, func(b *Book) error {
		if !b.Enabled || !b.Settings().InjectSkill {
			return errors.New("此项目未开启记忆 Skill")
		}
		for _, n := range b.AllNotes() {
			if n.Key == key && (!n.Expired(time.Now()) || input.Temporary()) && (n.Pinned || n.SourceTurn == "") {
				return errors.New("不能覆盖手动或置顶记忆")
			}
			if n.Key != key && !n.Dormant && !n.Expired(time.Now()) && n.Temporary() == input.Temporary() && normalized(n.Text) == normalized(text) {
				return nil
			}
		}
		if len(b.Notes)+len(b.Temporary) >= maxNotes-16 && !slices.ContainsFunc(*b.layer(input.Temporary()), func(n Note) bool { return n.Key == key }) {
			i := slices.IndexFunc(b.Notes, func(n Note) bool { return n.Dormant && !n.Pinned && n.SourceTurn != "" })
			if i < 0 {
				return errors.New("自动记忆已满")
			}
			b.Notes = slices.Delete(b.Notes, i, i+1)
		}
		if err := b.putNote(Note{Key: key, Text: text, Kind: input.Kind, ExpiresAt: input.ExpiresAt, SourceTurn: turn, SourceSession: session}); err != nil {
			return err
		}
		b.LastProcessed = time.Now().UTC()
		return nil
	})
}
