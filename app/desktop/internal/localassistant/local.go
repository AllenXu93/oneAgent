// Package localassistant connects the optional bundled desktop assistant.
// An app without the helper continues to use the shared Gateway route.
package localassistant

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/internal/assistantlocal"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
)

func Bundled() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	info, err := os.Stat(filepath.Join(filepath.Dir(exe), "../Resources/bin/oneagent-assistant"))
	return err == nil && info.Mode().IsRegular()
}

// Separate data and sockets across Gateway credentials. A connection change
// must never put a question into another user's conversation.
type Location struct {
	Dir, Socket string
}

func Paths(home string, route config.GatewayRoute) Location {
	scope := fmt.Sprintf("%x", sha256.Sum256([]byte(route.URL+"\x00"+route.Token)))
	dir := filepath.Join(home, ".local", "state", "oneagent-assistant", scope[:24])
	return Location{dir, filepath.Join(dir, "run", "bot.sock")}
}

const Owner = assistantlocal.Owner

func Call(ctx context.Context, socket string, p gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error) {
	return assistantlocal.Call(ctx, socket, p)
}
