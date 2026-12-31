package fakecli

import (
	"encoding/json"
	"os"
)

func fakeCodexQueue(method, path, thread, clientID, submissionID, text string, raw []byte, respond func(any)) {
	var saved struct {
		Thread string `json:"thread"`
		Client string `json:"client"`
		Text   string `json:"text"`
	}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &saved)
	}
	turns := []any{map[string]any{"id": "turn-1", "status": "completed"}}
	_, handedOff := os.Stat(path + ".handoff")
	_, dispatched := os.Stat(path + ".start")
	_, finished := os.Stat(path + ".finish")
	entry := func(client string) map[string]any {
		return map[string]any{"id": "queued-1", "clientUserMessageId": client}
	}
	switch method {
	case "thread/queue/add":
		saved.Thread, saved.Client, saved.Text = thread, clientID, text
		data, _ := json.Marshal(saved)
		_ = os.WriteFile(path, data, 0600)
		_ = os.WriteFile(path+".request", raw, 0600)
		if os.Getenv("FAKE_CODEX_QUEUE_NO_RECEIPT") != "" {
			respond(map[string]any{})
		} else {
			respond(map[string]any{"queuedSubmission": entry(clientID)})
		}
	case "thread/queue/list":
		var data []any
		if saved.Thread == thread && saved.Client != "" && dispatched != nil && handedOff != nil {
			data = append(data, entry(saved.Client))
		}
		respond(map[string]any{"data": data})
	case "thread/queue/delete":
		deleted := saved.Thread == thread && saved.Client != "" && submissionID == "queued-1" && dispatched != nil
		if deleted {
			_ = os.Remove(path)
		}
		respond(map[string]any{"deleted": deleted})
	case "thread/turns/list":
		if saved.Thread == thread && saved.Client != "" && dispatched == nil {
			// The read-only connection reports an external running turn as interrupted.
			status := "interrupted"
			items := []any{
				map[string]any{"type": "userMessage", "clientId": saved.Client},
				map[string]any{"type": "reasoning", "id": "reasoning-1", "summary": []string{"examining the request"}, "completedAtMs": 1},
				map[string]any{"type": "commandExecution", "id": "shell-1", "command": "pwd", "status": "completed",
					"aggregatedOutput": "working directory", "completedAtMs": 2},
			}
			if finished == nil {
				status = "completed"
				items = append(items, map[string]any{"type": "agentMessage", "id": "reply-2", "text": "queued " + saved.Text})
			}
			turns = append([]any{map[string]any{"id": "external-turn", "status": status, "items": items}}, turns...)
		}
		var request struct {
			Params struct {
				Limit int `json:"limit"`
			} `json:"params"`
		}
		if _, err := os.Stat(path + ".advanced"); err == nil {
			turns = []any{map[string]any{"id": "later", "status": "inProgress"}}
		}
		if json.Unmarshal(raw, &request) == nil && request.Params.Limit == 1 {
			turns = turns[:1]
		}
		respond(map[string]any{"data": turns})
	}
}
