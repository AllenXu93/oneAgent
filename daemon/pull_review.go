//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/AllenXu93/oneAgent/pkg/pullreview"
	"github.com/AllenXu93/oneAgent/store"
)

type pullReviewReply struct {
	Repository string          `json:"repository"`
	Result     json.RawMessage `json:"result"`
}

func (d *daemon) commandPullReview(ctx context.Context, command store.Command) (pullReviewReply, error) {
	var out pullReviewReply
	if !d.cfg.Remote.GitHubReviews || d.db == nil {
		return out, errors.New("GitHub reviews are disabled on the target machine")
	}
	if command.PullRequest == nil {
		return out, errors.New("pull request query is required")
	}
	q := *command.PullRequest
	if err := q.Validate(); err != nil {
		return out, err
	}
	row, err := d.db.GetSession(ctx, store.Ref{Machine: d.cfg.Machine, Engine: command.Engine, NativeID: command.NativeID})
	if err != nil || row.CWD == "" || row.Owner != "" {
		return out, errors.New("target session or working directory was not found")
	}
	git := exec.CommandContext(ctx, "git", "remote", "get-url", "origin")
	git.Dir = row.CWD
	remote, err := git.Output()
	if err != nil {
		return out, errors.New("the target session has no Git origin")
	}
	repo, err := pullreview.Repo(string(remote))
	if err != nil {
		return out, err
	}
	out.Repository = repo
	endpoint := "repos/" + repo + "/pulls"
	switch q.View {
	case "list":
	case "detail", "submit":
		endpoint += "/" + strconv.Itoa(q.Number)
	case "files", "reviews":
		endpoint += "/" + strconv.Itoa(q.Number) + "/" + q.View
	}
	if q.View == "submit" {
		if !d.cfg.Remote.GitHubReviewWrite {
			return out, errors.New("submitting GitHub reviews is disabled on the target machine")
		}
		current, err := githubPullAPI(ctx, endpoint, nil)
		if err != nil {
			return out, err
		}
		var detail struct {
			State string
			Head  struct{ SHA string }
		}
		if err := json.Unmarshal(current, &detail); err != nil {
			return out, errors.New("could not confirm the pull request revision")
		}
		if detail.State != "open" || detail.Head.SHA != q.Head {
			return out, errors.New("pull request closed or changed; reload it before submitting a review")
		}
		in, err := json.Marshal(map[string]string{"commit_id": q.Head, "event": q.Event, "body": q.Body})
		if err != nil {
			return out, err
		}
		out.Result, err = githubPullAPI(ctx, endpoint+"/reviews", in)
		return out, err
	}
	if q.View != "detail" {
		endpoint += fmt.Sprintf("?per_page=20&page=%d", max(1, q.Page))
		if q.View == "list" {
			endpoint += "&state=open"
		}
	}
	out.Result, err = githubPullAPI(ctx, endpoint, nil)
	return out, err
}

func githubPullAPI(ctx context.Context, endpoint string, body []byte) (json.RawMessage, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "api", "--hostname", "github.com", "--header", "Accept: application/vnd.github+json", endpoint)
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1")
	if body != nil {
		cmd.Args = append(cmd.Args, "--method", "POST", "--input", "-")
		cmd.Stdin = strings.NewReader(string(body))
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, errors.New("GitHub CLI is unavailable on the target machine")
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, pullreview.MaxResponse+1))
	if readErr != nil || len(data) > pullreview.MaxResponse {
		cancel()
		_ = cmd.Wait()
		return nil, errors.New("GitHub response could not be read within the size limit")
	}
	if err := cmd.Wait(); err != nil {
		return nil, errors.New("GitHub rejected the request; check repository access and the target machine’s gh credentials")
	}
	if !json.Valid(data) {
		return nil, errors.New("GitHub returned invalid data")
	}
	return data, nil
}
