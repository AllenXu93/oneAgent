//go:build darwin || linux

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/AllenXu93/oneAgent/gatewayapi"
	"github.com/AllenXu93/oneAgent/store"
	"io"
	"net/http"
	"strconv"
	"time"
)

func (g *Gateway) runAssistantPush(ctx context.Context, client *http.Client, endpoint, token string) {
	devices, ok := g.store.(store.AssistantPushStore)
	if !ok {
		return
	}
	owners := map[string]string{}
	var names []string
	for name, t := range g.tokens {
		if t.Ingest || t.AssistantOwner == "" {
			continue
		}
		k := notificationOwner(name, t)
		owners[k] = t.AssistantOwner
		names = append(names, k)
	}
	if len(names) == 0 {
		return
	}
	socket := assistantHTTP(g.assistantSocket)
	defer socket.CloseIdleConnections()
	for ctx.Err() == nil {
		rows, err := devices.AssistantDevices(ctx, names)
		if err == nil {
			for _, d := range rows {
				if owner := owners[d.Owner]; owner != "" {
					pushAssistantPage(ctx, devices, d, owner, socket, client, endpoint, token)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func pushAssistantPage(ctx context.Context, s store.AssistantPushStore, d store.AssistantDevice, owner string, socket, client *http.Client, endpoint, token string) {
	raw, _ := json.Marshal(gatewayapi.AssistantRequest{Op: "notifications", Scope: d.Scope, After: d.Cursor})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/assistant", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Assistant-Owner", owner)
	res, err := socket.Do(req)
	if err != nil {
		return
	}
	defer res.Body.Close()
	var out gatewayapi.AssistantSnapshot
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 256<<10)).Decode(&out) != nil || !out.Enabled {
		return
	}
	page := out.Alerts
	if page == nil || page.Scope == "" || page.Next < 1 {
		return
	}
	// First registration and store replacements start with a silent baseline.
	if d.Cursor > 0 && d.Scope == page.Scope {
		for _, item := range page.Items {
			if item.ID <= d.Cursor || item.ID > page.Next || item.Thread == "" {
				continue
			}
			label := map[string]string{"attention": "助理需要你跟进", "alarm": "助理闹钟", "report": "助理有新汇报"}[item.Kind]
			if label == "" {
				continue
			}
			ok, err := s.AdvanceAssistant(ctx, d, page.Scope, item.ID)
			if err != nil || !ok {
				return
			}
			d.Cursor = item.ID
			payload := map[string]any{"to": d.PushToken, "title": "oneAgent · " + label, "channelId": completionChannelID,
				"data": map[string]string{"assistant_id": item.Thread, "alert_kind": item.Kind, "alert_id": strconv.FormatInt(item.ID, 10), "assistant_scope": page.Scope, "device_id": d.DeviceID}}
			if d.PreviewTitles {
				payload["body"] = item.Title
			}
			inactive, err := postExpo(ctx, client, endpoint, token, payload)
			if inactive {
				_ = s.RemovePushToken(ctx, d.Owner, d.DeviceID, d.PushToken)
				return
			}
			if err != nil {
				return
			}
		}
	}
	if page.Next != d.Cursor || page.Scope != d.Scope {
		_, _ = s.AdvanceAssistant(ctx, d, page.Scope, page.Next)
	}
}
