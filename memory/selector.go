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
	"time"
)

//go:embed select.py
var selectorScript string

// LocalSelector uses an isolated Python environment, offline weights and no
// network listener. Data goes over stdin, never in process arguments or logs.
func LocalSelector(dir string) Selector {
	return func(ctx context.Context, lines []string) ([]int, error) {
		if dir == "" {
			var selected []int
			for i, line := range lines {
				if durable.MatchString(line) {
					selected = append(selected, i)
				}
			}
			return selected, nil
		}
		if !filepath.IsAbs(dir) {
			return nil, fmt.Errorf("mlx-dir must be absolute")
		}
		ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		data, err := json.Marshal(lines)
		if err != nil {
			return nil, err
		}
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "venv/bin/python"), "-I", "-c", selectorScript, filepath.Join(dir, "model"))
		cmd.Dir = dir
		cmd.Stdin = bytes.NewReader(data)
		raw, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("offline memory classification: %w", err)
		}
		var selected []int
		if err = json.Unmarshal(raw, &selected); err != nil {
			return nil, fmt.Errorf("invalid memory selection")
		}
		return selected, nil
	}
}
