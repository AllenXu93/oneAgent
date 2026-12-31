//go:build darwin || linux

package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/AllenXu93/oneAgent/pkg/collect"
	"github.com/AllenXu93/oneAgent/store/local"
)

// The collected user event retains its original file offset. At that offset
// Codex writes the prompt immediately before its UserMessage completion, which
// has the caller's stable client ID even when Codex resized an attachment.
func (s *Conversations) codexQueueClientID(ctx context.Context, key local.Key, offset int64) string {
	cached := s.media[key]
	if id := cached.queueIDs[offset]; id != "" {
		return id
	}
	progress, ok, err := s.db.ProgressOf(ctx, key)
	if err != nil || !ok || progress.Excluded || progress.Missing || offset < 0 || offset >= progress.Offset {
		return ""
	}
	source := collect.Source{Engine: key.Engine, NativeID: key.NativeID, Path: progress.Path, Compressed: strings.HasSuffix(progress.Path, ".zst")}
	file, err := collect.Open(source)
	if err != nil {
		return ""
	}
	defer file.Close()
	if seeker, ok := file.(io.Seeker); ok {
		if _, err := seeker.Seek(offset, io.SeekStart); err != nil {
			return ""
		}
	} else if _, err := io.CopyN(io.Discard, file, offset); err != nil {
		return ""
	}
	reader := bufio.NewReader(io.LimitReader(file, progress.Offset-offset))
	id := codexQueuePromptPair(reader, key.NativeID)
	if id != "" && cached.generation == progress.Generation {
		if cached.queueIDs == nil {
			cached.queueIDs = make(map[int64]string)
		}
		cached.queueIDs[offset] = id
		s.media[key] = cached
	}
	return id
}

func codexQueuePromptPair(reader *bufio.Reader, threadID string) string {
	var prompt struct {
		Type    string `json:"type"`
		Payload struct {
			Type     string `json:"type"`
			Role     string `json:"role"`
			Metadata struct {
				TurnID string `json:"turn_id"`
			} `json:"internal_chat_message_metadata_passthrough"`
		} `json:"payload"`
	}
	line, err := reader.ReadBytes('\n')
	if err != nil || json.Unmarshal(line, &prompt) != nil || prompt.Type != "response_item" ||
		prompt.Payload.Type != "message" || prompt.Payload.Role != "user" || prompt.Payload.Metadata.TurnID == "" {
		return ""
	}
	var complete struct {
		Type    string `json:"type"`
		Payload struct {
			Type     string `json:"type"`
			ThreadID string `json:"thread_id"`
			TurnID   string `json:"turn_id"`
			Item     struct {
				Type     string `json:"type"`
				ClientID string `json:"client_id"`
			} `json:"item"`
		} `json:"payload"`
	}
	line, err = reader.ReadBytes('\n')
	if err != nil || json.Unmarshal(line, &complete) != nil || complete.Type != "event_msg" ||
		complete.Payload.Type != "item_completed" || complete.Payload.Item.Type != "UserMessage" ||
		complete.Payload.ThreadID != threadID || complete.Payload.TurnID != prompt.Payload.Metadata.TurnID {
		return ""
	}
	return complete.Payload.Item.ClientID
}
