package view

import (
	"context"
	"github.com/AllenXu93/oneAgent/gatewayapi"
	"github.com/egoist/mygo"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var alertKey = regexp.MustCompile("^[A-Za-z0-9_-]{8,100}$")

func assistantBanner(scope string, item gatewayapi.AssistantAlert) (mygo.NotificationOptions, bool) {
	label := map[string]string{"report": "助理有新汇报", "alarm": "助理闹钟", "attention": "助理需要你跟进"}[item.Kind]
	if label == "" || !alertKey.MatchString(scope) || !alertKey.MatchString(item.Thread) || item.ID <= 1 {
		return mygo.NotificationOptions{}, false
	}
	q := url.Values{"scope": {scope}, "thread": {item.Thread}, "event": {strconv.FormatInt(item.ID, 10)}}
	return mygo.NotificationOptions{ID: "assistant?" + q.Encode(), Title: "oneAgent · " + label, Silent: true}, true
}

func assistantDestination(id string) (gatewayapi.AssistantRequest, bool) {
	raw, ok := strings.CutPrefix(id, "assistant?")
	q, err := url.ParseQuery(raw)
	n, e := strconv.ParseInt(q.Get("event"), 10, 64)
	if !ok || err != nil || e != nil || n <= 1 || !alertKey.MatchString(q.Get("thread")) || !alertKey.MatchString(q.Get("scope")) {
		return gatewayapi.AssistantRequest{}, false
	}
	return gatewayapi.AssistantRequest{Op: "open", ThreadID: q.Get("thread"), Scope: q.Get("scope")}, true
}

func (a *App) startAssistantNotifications(ctx context.Context, win *mygo.Window) {
	src, ok := a.src.(assistantSource)
	if !ok {
		return
	}
	go func() {
		cache, _ := os.UserCacheDir()
		if cache != "" {
			cache = filepath.Join(cache, "oneAgent", "assistant-notifications")
			if os.MkdirAll(cache, 0700) != nil {
				cache = ""
			}
		}
		pollAssistant(ctx, src, cache, 3*time.Second, func(scope string, item gatewayapi.AssistantAlert) {
			opts, valid := assistantBanner(scope, item)
			if !valid {
				return
			}
			win.Update(func() {
				if ctx.Err() != nil || !a.notificationsEnabled() {
					return
				}
				if st := a.assistant; st != nil && st.data.ThreadID == item.Thread && st.profile == nil && st.templates == nil && st.list.AtEnd() && a.foreground() {
					return
				}
				a.showSystemBanner(ctx, opts)
			})
		})
	}()
}

// The server always establishes a silent baseline. Resume a known store
// from its own cursor, including answers committed while the window was closed.
func pollAssistant(ctx context.Context, src assistantSource, cache string, interval time.Duration, receive func(string, gatewayapi.AssistantAlert)) {
	var after int64
	var scope, path string
	for ctx.Err() == nil {
		call, cancel := context.WithTimeout(ctx, 6*time.Second)
		out, err := src.Assistant(call, gatewayapi.AssistantRequest{Op: "notifications", After: after, Scope: scope})
		cancel()
		page := out.Alerts
		wait := interval
		if err != nil || !out.Enabled || page == nil || page.Next < 1 || !alertKey.MatchString(page.Scope) {
			wait = 30 * time.Second
		} else {
			if page.Scope != scope {
				scope = page.Scope
				after = page.Next
				if cache != "" {
					path = filepath.Join(cache, scope)
					raw, _ := os.ReadFile(path)
					if saved, _ := strconv.ParseInt(string(raw), 10, 64); saved > 0 && saved < after {
						after = saved
						continue
					}
				}
			} else {
				for _, item := range page.Items {
					if item.ID > after && item.ID <= page.Next {
						receive(scope, item)
					}
				}
				if len(page.Items) >= 64 && page.Next > after {
					wait = 0
				}
				if after == page.Next {
					path = ""
				}
				after = page.Next
			}
			if cache != "" && path != "" {
				_ = os.WriteFile(path, []byte(strconv.FormatInt(after, 10)), 0600)
			}
			if cache != "" {
				path = filepath.Join(cache, scope)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
