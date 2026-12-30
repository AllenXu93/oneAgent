//go:build darwin || linux

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

const expoSendURL = "https://exp.host/--/api/v2/push/send"

// Matches the silent channel created by the mobile app before registration.
const completionChannelID = "expo_notifications_fallback_notification_channel"

// RunExpoPush runs only when explicitly enabled by the gateway operator.
func (g *Gateway) RunExpoPush(ctx context.Context, accessToken string) {
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if g.assistantSocket != "" {
		go g.runAssistantPush(ctx, client, expoSendURL, accessToken)
	}
	g.runExpoPush(ctx, client, expoSendURL, accessToken)
}

func (g *Gateway) runExpoPush(ctx context.Context, client *http.Client, endpoint, accessToken string) {
	s, ok := g.store.(store.PushStore)
	if !ok {
		return
	}
	var owners []string
	for name, t := range g.tokens {
		if !t.Ingest || t.Control {
			owners = append(owners, notificationOwner(name, t))
		}
	}
	machines := slices.Collect(maps.Keys(g.allowed))
	for ctx.Err() == nil {
		p, err := s.ClaimPush(ctx, owners, machines)
		if err != nil {
			err = errors.New("could not claim device delivery")
		} else if p != nil {
			var inactive bool
			inactive, err = sendExpo(ctx, client, endpoint, accessToken, *p)
			if inactive {
				if s.RemovePushToken(ctx, p.Owner, p.Device.DeviceID, p.Device.PushToken) != nil {
					err = errors.New("could not remove inactive device")
				}
			}
			if err == nil {
				continue
			}
		}
		if err != nil && ctx.Err() == nil {
			fmt.Fprintln(g.log, "completion push:", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func sendExpo(ctx context.Context, client *http.Client, endpoint, accessToken string, p store.PushDelivery) (inactive bool, err error) {
	// Sound is omitted. Only an explicit device preference exposes a title.
	payload := struct {
		To        string            `json:"to"`
		Title     string            `json:"title"`
		Body      string            `json:"body,omitempty"`
		ChannelID string            `json:"channelId"`
		Data      map[string]string `json:"data"`
	}{
		To: p.Device.PushToken, Title: store.CompletionLabel(p.Event.Status), ChannelID: completionChannelID,
		Data: map[string]string{"session": p.Event.Session, "turn_id": p.Event.TurnID, "status": p.Event.Status, "device_id": p.Device.DeviceID},
	}
	if p.Device.PreviewTitles {
		payload.Body = p.Event.Title
	}
	return postExpo(ctx, client, endpoint, accessToken, payload)
}
func postExpo(ctx context.Context, client *http.Client, endpoint, accessToken string, payload any) (bool, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		// Transport diagnostics can contain provider or device credentials.
		return false, errors.New("Expo request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("Expo HTTP %d", resp.StatusCode)
	}
	var result struct {
		Data struct {
			Status  string `json:"status"`
			Details struct {
				Error string `json:"error"`
			} `json:"details"`
		} `json:"data"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result); err != nil {
		return false, errors.New("invalid Expo response")
	}
	if result.Data.Status == "ok" {
		return false, nil
	}
	if result.Data.Details.Error == "DeviceNotRegistered" {
		return true, nil
	}
	return false, errors.New("Expo rejected completion push")
}
