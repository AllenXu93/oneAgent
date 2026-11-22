package pullreview

import (
	"errors"
	"regexp"
	"strings"
)

const MaxResponse = 3 << 20

type Request struct {
	Number int    `json:"number,omitempty"`
	Page   int    `json:"page,omitempty"`
	View   string `json:"view,omitempty"` // list, detail, files, reviews or submit
	Head   string `json:"head,omitempty"`
	Event  string `json:"event,omitempty"`
	Body   string `json:"body,omitempty"`
}

var githubRemote = regexp.MustCompile(`^(?:https://github\.com/|ssh://git@github\.com/|git@github\.com:)([a-zA-Z0-9][a-zA-Z0-9-]{0,38})/([a-zA-Z0-9_.-]{1,100})$`)
var commitSHA = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)

func Repo(remote string) (string, error) {
	match := githubRemote.FindStringSubmatch(strings.TrimSpace(remote))
	if len(match) != 3 {
		return "", errors.New("session origin must point to a GitHub repository")
	}
	name := strings.TrimSuffix(match[2], ".git")
	if name == "" || name == "." || name == ".." {
		return "", errors.New("session origin must point to a GitHub repository")
	}
	return match[1] + "/" + name, nil
}

func (r Request) Validate() error {
	if r.Page < 0 || r.Page > 100 || r.Number < 0 || r.Number > 1<<31-1 {
		return errors.New("invalid pull request or page number")
	}
	if r.View != "submit" && (r.Head != "" || r.Event != "" || r.Body != "") {
		return errors.New("review fields require the submit operation")
	}
	switch r.View {
	case "list":
		if r.Number != 0 {
			return errors.New("omit the pull request number for a list")
		}
	case "detail", "files", "reviews":
		if r.Number == 0 {
			return errors.New("a pull request number is required")
		}
	case "submit":
		if r.Number == 0 || !commitSHA.MatchString(r.Head) || len(r.Body) > 12000 {
			return errors.New("a pull request number, head SHA and review text up to 12000 bytes are required")
		}
		switch r.Event {
		case "APPROVE":
		case "COMMENT", "REQUEST_CHANGES":
			if strings.TrimSpace(r.Body) == "" {
				return errors.New("a review comment is required")
			}
		default:
			return errors.New("invalid review decision")
		}
	default:
		return errors.New("invalid pull request operation")
	}
	return nil
}
