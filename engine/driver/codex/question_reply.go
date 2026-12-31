package codex

import (
	"encoding/json"
	"regexp"
	"strings"
)

type questionReply struct {
	ID       string `json:"questionItemId"`
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// Some copied transcripts lose the escaping inside the nested JSON ID.
// Repair only this specific tuple, never the question or the user's text.
var unescapedQuestionID = regexp.MustCompile(`("questionItemId"\s*:\s*)"\["request_user_input_async",\s*"(call_[a-zA-Z0-9_-]+)",\s*([0-9]+)\]"`)

func questionReplies(text string) []questionReply {
	body, ok := strings.CutPrefix(strings.TrimSpace(text), "<send_user_message_question_reply>")
	if !ok {
		return nil
	}
	body, ok = strings.CutSuffix(body, "</send_user_message_question_reply>")
	if !ok {
		return nil
	}

	var replies []questionReply
	if json.Unmarshal([]byte(body), &replies) != nil {
		fixed := unescapedQuestionID.ReplaceAllString(body, `$1"[\"request_user_input_async\",\"$2\",$3]"`)
		if fixed == body || json.Unmarshal([]byte(fixed), &replies) != nil {
			return nil
		}
	}
	for _, r := range replies {
		if strings.TrimSpace(r.ID) == "" || strings.TrimSpace(r.Question) == "" || strings.TrimSpace(r.Answer) == "" {
			return nil
		}
	}
	return replies
}

// A completed reply is a single user message, never a pending approval.
func decodeReply(text string) (string, bool) {
	replies := questionReplies(text)
	if len(replies) == 0 {
		return "", false
	}
	var pairs []string
	for _, r := range replies {
		q := strings.ReplaceAll(strings.TrimSpace(r.Question), "\n", "\n> ")
		pairs = append(pairs, "> "+q+"\n\n"+r.Answer)
	}
	return strings.Join(pairs, "\n\n"), true
}
