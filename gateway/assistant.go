package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
)

func assistantHTTP(socket string) *http.Client {
	return &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{IdleConnTimeout: 30 * time.Second, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}},
	}
}
func assistantHandler(socket string) handler {
	client := assistantHTTP(socket)
	unavailable := statusError{http.StatusServiceUnavailable, errors.New("助理离线，请检查 Gateway 的助理服务")}
	return func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Cache-Control", "no-store")
		token := authOf(r).Token
		if token.AssistantOwner == "" || token.Ingest {
			return forbidden("此设备未获助理访问权限")
		}
		if socket == "" {
			return unavailable
		}
		var input gatewayapi.AssistantRequest
		if err := decodeLimit(r, &input, 64<<10); err != nil {
			return err
		}
		if input.HostID != "" || input.Op == "hosts" {
			return badRequest("请使用机器助理接口")
		}
		admin := (input.Op == "create" && input.Profile != nil && input.Profile.Body != "") || input.Op == "settings" || input.Op == "save" || input.Op == "profile" || input.Op == "save_profile"
		if admin && !token.Control {
			return forbidden("修改助理设置需要控制权限")
		}
		if input.Op != "save" {
			input.Config = nil
		}
		data, err := json.Marshal(input)
		if err != nil {
			return badRequest("无效的助理请求")
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, "http://localhost/assistant", bytes.NewReader(data))
		if err != nil {
			return unavailable
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Assistant-Owner", token.AssistantOwner)
		resp, err := client.Do(req)
		if err != nil {
			return unavailable
		}
		defer resp.Body.Close()
		if resp.StatusCode == 403 {
			return forbidden("此设备未获助理访问权限")
		}
		dec := json.NewDecoder(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode == 400 {
			var message struct {
				Error string `json:"error"`
			}
			if dec.Decode(&message) == nil && message.Error != "" {
				return badRequest("%s", message.Error)
			}
		}
		var out gatewayapi.AssistantSnapshot
		if resp.StatusCode != 200 || dec.Decode(&out) != nil || out.Threads == nil || out.Messages == nil {
			return unavailable
		}
		if !admin {
			out.Settings = nil
			out.Profile = nil
		}
		writeJSON(w, http.StatusOK, out)
		return nil
	}
}
