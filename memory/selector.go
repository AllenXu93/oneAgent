//go:build darwin || linux

package memory

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

//go:embed select.py
var selectorScript string

// Only indices and two known categories can cross the model boundary.
type selection struct {
	Facts       []int `json:"facts"`
	Preferences []int `json:"preferences"`
}
type classifier func(context.Context, []string) (selection, error)

func (v selection) kinds(lines []string) (map[int]string, error) {
	kinds := map[int]string{}
	for kind, ids := range map[string][]int{Fact: v.Facts, Preference: v.Preferences} {
		for _, id := range ids {
			if id < 0 || id >= len(lines) || kinds[id] != "" {
				return nil, fmt.Errorf("记忆分析返回越界或重复编号")
			}
			kinds[id] = kind
			if strings.HasPrefix(lines[id], "问题「") {
				kinds[id] = Fact
			}
		}
	}
	return kinds, nil
}

func inferred(lines []string, ids []int) selection {
	var v selection
	for _, id := range ids {
		if id >= 0 && id < len(lines) && (Note{Text: lines[id]}).Type() == Preference {
			v.Preferences = append(v.Preferences, id)
		} else {
			v.Facts = append(v.Facts, id)
		}
	}
	return v
}

// LocalSelector uses an isolated Python environment, offline weights and no
// network listener. Data goes over stdin, never in process arguments or logs.
func LocalSelector(dir string) Selector {
	return func(ctx context.Context, lines []string) ([]int, error) {
		picked, err := localClassifier(dir)(ctx, lines)
		ids := slices.Concat(picked.Facts, picked.Preferences)
		slices.Sort(ids)
		return ids, err
	}
}

func (s Store) DrainLocal(ctx context.Context, dir string) (int, error) {
	return s.drainClassified(ctx, localClassifier(dir), nil)
}

func localClassifier(dir string) classifier {
	return func(ctx context.Context, lines []string) (selection, error) {
		if dir == "" {
			var selected []int
			for i, line := range lines {
				if durable.MatchString(line) {
					selected = append(selected, i)
				}
			}
			return inferred(lines, selected), nil
		}
		if !filepath.IsAbs(dir) {
			return selection{}, fmt.Errorf("mlx-dir must be absolute")
		}
		ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		data, err := json.Marshal(lines)
		if err != nil {
			return selection{}, err
		}
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "venv/bin/python"), "-I", "-c", selectorScript, filepath.Join(dir, "model"))
		cmd.Dir = dir
		cmd.Stdin = bytes.NewReader(data)
		raw, err := cmd.Output()
		if err != nil {
			return selection{}, fmt.Errorf("offline memory classification: %w", err)
		}
		var selected selection
		if err = json.Unmarshal(raw, &selected); err != nil || selected.Facts == nil || selected.Preferences == nil {
			return selection{}, fmt.Errorf("invalid memory selection")
		}
		return selected, nil
	}
}
