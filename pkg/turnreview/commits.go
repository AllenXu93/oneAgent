package turnreview

import (
	"context"
	"strconv"
	"strings"
	"time"
)

const maxReflogEntries = 1024

// commitFallback only uses the HEAD reflog of the recorded worktree. The
// resulting diff covers commits made during the turn's time window, which
// can include changes from another process using the same worktree.
func commitFallback(ctx context.Context, value *record, finished time.Time) {
	started := value.StartedAt
	if started.IsZero() && value.Summary.Reason == ReasonWorktreeLimit && value.Before.Commit == "" {
		// Older records only saved the time of the failed starting checkpoint.
		started = value.ChangedAt
	}
	if started.IsZero() || !finished.After(started) {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, queryTime)
	defer cancel()
	repo, err := discover(ctx, value.Repo.Worktree)
	if err != nil || repo != value.Repo {
		return
	}
	before, after := commitSpan(ctx, repo, started.Unix(), finished.Unix())
	if after == "" {
		return
	}
	files, _, err := manifest(ctx, repo, point{Commit: before}, point{Commit: after})
	if err != nil || len(files) == 0 {
		return
	}

	value.Before, value.After = point{Commit: before}, point{Commit: after}
	value.Files = files
	value.Summary = Summary{
		Version: key(value.Ref, ReasonCommitFallback, before, after),
		Status:  StatusReady, Scope: ScopeWorkspace, Reason: ReasonCommitFallback,
		FileCount: len(files),
	}
	for _, file := range files {
		value.Summary.Added += file.Added
		value.Summary.Deleted += file.Deleted
	}
}

type reflogEntry struct {
	commit, parents, action string
	at                      int64
}

func commitSpan(ctx context.Context, repo repository, started, finished int64) (before, after string) {
	out, limited, err := run(ctx, repo.Worktree, nil, 1<<20, "reflog", "show", "--no-show-signature",
		"-n", strconv.Itoa(maxReflogEntries), "--date=raw", "--format=%H%x00%P%x00%gD%x00%gs", "-z", "HEAD")
	if err != nil || limited || len(out) == 0 {
		return "", ""
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields)%4 != 0 {
		return "", ""
	}
	entries := make([]reflogEntry, 0, len(fields)/4)
	for i := 0; i < len(fields); i += 4 {
		date, ok := strings.CutPrefix(fields[i+2], "HEAD@{")
		seconds, _, _ := strings.Cut(date, " ")
		at, err := strconv.ParseInt(seconds, 10, 64)
		if !ok || err != nil || len(entries) > 0 && at > entries[len(entries)-1].at {
			return "", ""
		}
		entries = append(entries, reflogEntry{commit: fields[i], parents: fields[i+1], action: fields[i+3], at: at})
	}
	if len(entries) == maxReflogEntries && entries[len(entries)-1].at > started {
		return "", ""
	}

	headMoved := false
	for i, entry := range entries {
		// Reflogs store whole seconds. Leave ambiguous boundary seconds out.
		if entry.at >= finished {
			continue
		}
		if entry.at <= started {
			break
		}
		action, _, _ := strings.Cut(entry.action, ":")
		var previous reflogEntry
		if i+1 < len(entries) {
			previous = entries[i+1]
		}
		switch action {
		case "commit", "commit (merge)":
			parent, _, _ := strings.Cut(entry.parents, " ")
			if headMoved || parent == "" || parent != previous.commit {
				return "", ""
			}
			before = parent
		case "commit (amend)":
			if headMoved || previous.commit == "" || entry.parents != previous.parents {
				return "", ""
			}
			before = previous.commit
		case "commit (initial)":
			if headMoved || entry.parents != "" {
				return "", ""
			}
			tree, _, err := run(ctx, repo.Worktree, nil, 128, "hash-object", "-t", "tree", "--stdin")
			if err != nil {
				return "", ""
			}
			before = strings.TrimSpace(string(tree))
		default:
			headMoved = headMoved || previous.commit != "" && entry.commit != previous.commit
			continue
		}
		if after == "" {
			after = entry.commit
		}
	}
	return before, after
}
