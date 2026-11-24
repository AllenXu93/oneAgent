package handoff

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/AllenXu93/oneAgent/store"
	"io/fs"
	"os"
	"strings"
	"unicode/utf8"
)

const MaxWorkspaceRules = 32 << 10

type WorkspaceRules struct {
	Shared string            `json:"shared"`
	CLI    map[string]string `json:"cli,omitempty"`
}

func (rules WorkspaceRules) ForCLI(engine string) string {
	parts := make([]string, 0, 2)
	for _, text := range []string{rules.Shared, rules.CLI[engine]} {
		if strings.TrimSpace(text) != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (rules WorkspaceRules) Validate() error {
	total := len(rules.Shared)
	valid := func(text string) bool { return utf8.ValidString(text) && !strings.ContainsRune(text, 0) }
	if !valid(rules.Shared) {
		return errors.New("workspace rules must be valid UTF-8 without NUL")
	}
	for _, extra := range rules.CLI {
		total += len(extra)
		if !valid(extra) {
			return errors.New("workspace rules must be valid UTF-8 without NUL")
		}
	}
	if total > MaxWorkspaceRules {
		return errors.New("workspace rules exceed 32 KiB")
	}
	return nil
}

type WorkspaceRulesVersion struct {
	WorkspaceRules
	Revision string `json:"revision"`
}

type WorkspaceRulesStore interface {
	Documents
	CompareWorkspaceRules(context.Context, string, []byte, []byte) (bool, error)
}

func ReadWorkspaceRules(ctx context.Context, docs WorkspaceRulesStore, group string) (WorkspaceRulesVersion, []byte, error) {
	var rules WorkspaceRulesVersion
	raw, err := docs.GetHandoff(ctx, store.WorkspaceRulesKind, Digest([]byte(group)))
	if errors.Is(err, fs.ErrNotExist) {
		return rules, nil, nil
	}
	if err != nil {
		return rules, nil, err
	}
	err = json.Unmarshal(raw, &rules.WorkspaceRules)
	rules.Revision = Digest(raw)
	return rules, raw, err
}

func (d *Directory) CompareWorkspaceRules(ctx context.Context, id string, previous, next []byte) (bool, error) {
	path, err := d.path(store.WorkspaceRulesKind, id)
	if err != nil {
		return false, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err = ctx.Err(); err != nil {
		return false, err
	}
	current, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if !bytes.Equal(current, previous) {
		return false, nil
	}
	err = writeDocument(path, next)
	return err == nil, err
}
