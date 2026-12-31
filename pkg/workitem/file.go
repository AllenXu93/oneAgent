package workitem

import (
	"context"
	"path/filepath"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

// RegisterFile keeps a verified primary file separate from session-derived work.
// Its identity survives repeated imports and it never creates a turn or usage.
func (s *Service) RegisterFile(ctx context.Context, report store.WorkReport, modified time.Time, originalOutputs ...string) (store.WorkItem, error) {
	return s.registerFile(ctx, report, modified, true, originalOutputs)
}

func (s *Service) PrepareFile(ctx context.Context, report store.WorkReport, modified time.Time) (store.WorkItem, error) {
	return s.registerFile(ctx, report, modified, false, nil)
}

func (s *Service) registerFile(ctx context.Context, report store.WorkReport, modified time.Time, update bool, originalOutputs []string) (store.WorkItem, error) {
	if Validate(report) != nil || len(report.Outputs) == 0 || modified.IsZero() {
		return store.WorkItem{}, ErrInvalidReport
	}
	primary := report.Outputs[0]
	if !filepath.IsAbs(primary) {
		return store.WorkItem{}, ErrInvalidReport
	}
	report = normalize(report)
	if !slices.Contains(report.Outputs, primary) {
		return store.WorkItem{}, ErrInvalidReport
	}
	report.Outputs = append([]string{primary}, slices.DeleteFunc(report.Outputs, func(p string) bool { return p == primary })...)
	item := store.WorkItem{Origin: "file", ID: "file-" + store.MessageIdentity(s.db.SourceID()+"/"+primary), Goal: report.Goal,
		Progress: report.Progress, Next: report.Next, Outputs: report.Outputs, References: report.References, UpdatedAt: modified.UTC()}
	if update {
		for _, path := range normalizeList(originalOutputs) {
			if safeText(path, 512) && path != "" && !slices.Contains(item.Outputs, path) {
				item.OriginalOutputs = append(item.OriginalOutputs, path)
			}
		}
		return item, s.db.PutWorkFile(ctx, item)
	}
	return s.db.EnsureWorkFile(ctx, item)
}
