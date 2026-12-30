// Package localassistant connects the optional bundled desktop assistant.
// An app without the helper continues to use the shared Gateway route.
package localassistant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/gatewayapi"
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

const Owner = "desktop"

func Call(ctx context.Context, socket string, p gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error) {
	var out gatewayapi.AssistantSnapshot
	client := &http.Client{Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}}
	data, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/assistant", bytes.NewReader(data))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Assistant-Owner", Owner)
	resp, err := client.Do(req)
	if err != nil {
		return out, errors.New("本机助理正在启动或已离线，请稍后重试")
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != 200 {
		var failure struct {
			Error string `json:"error"`
		}
		if resp.StatusCode == 400 && dec.Decode(&failure) == nil && failure.Error != "" {
			return out, errors.New(failure.Error)
		}
		return out, errors.New("本机助理请求失败")
	}
	if dec.Decode(&out) != nil || out.Threads == nil || out.Messages == nil {
		return gatewayapi.AssistantSnapshot{}, errors.New("本机助理响应异常")
	}
	out.Local = true
	return out, nil
}
