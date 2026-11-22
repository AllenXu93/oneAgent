//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/gatewayclient"
)

// RemoteSettings is the gateway client configuration as a window reads it. The
// token itself is never handed out, only whether one is stored, so the settings
// page can say it is set without putting the secret back on screen.
type RemoteSettings struct {
	Enabled   bool   `json:"enabled"`
	URL       string `json:"url"`
	TokenSet  bool   `json:"token_set"`
	CA        string `json:"ca"`
	Connected bool   `json:"connected"`
	Error     string `json:"error,omitempty"`
}

// RemoteSettingsChange is the settings page's save. An empty Token keeps the
// stored one, so a page that never received the secret can still change the
// other fields.
type RemoteSettingsChange struct {
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`
	Token   string `json:"token"`
	CA      string `json:"ca"`
}

// remoteClient is the gateway client to use, or nil when remote mode is off or
// the client could not be opened.
func (f *Fleet) remoteClient() fleetBackend {
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	if !f.remoteOn {
		return nil
	}
	return f.remote
}

// remoteError is why the gateway client is missing, or nil when remote mode is
// off or the client opened.
func (f *Fleet) remoteError() error {
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	if !f.remoteOn {
		return nil
	}
	return f.remoteErr
}

// remoteConfigured reports whether remote mode is on, even while the gateway
// has not answered yet.
func (f *Fleet) remoteConfigured() bool {
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	return f.remoteOn
}

// remoteGeneration changes whenever the gateway configuration is replaced. A
// failure from a connection made before the change belongs to the old server.
func (f *Fleet) remoteGeneration() int {
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	return f.remoteGen
}

// remoteAddress is the configured gateway address, or empty when none has been
// chosen. It is reported even while remote mode is off, so the settings page
// can offer turning it back on.
func (f *Fleet) remoteAddress() string {
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	return f.remoteURL
}

// RemoteSettings reports the current gateway configuration and connection.
func (f *Fleet) RemoteSettings() RemoteSettings {
	f.remoteCfgMu.RLock()
	st := RemoteSettings{
		Enabled: f.remoteOn, URL: f.remoteURL,
		TokenSet: f.remoteToken != "", CA: f.remoteCA,
	}
	openErr, on := f.remoteErr, f.remoteOn
	f.remoteCfgMu.RUnlock()
	if !on {
		return st
	}
	st.Connected = f.gatewayConnected()
	f.remoteMu.RLock()
	listErr := f.remoteListErr
	f.remoteMu.RUnlock()
	switch {
	case openErr != nil:
		st.Error = openErr.Error()
	case listErr != nil:
		st.Error = listErr.Error()
	}
	return st
}

// SetRemote turns remote mode on or off and applies a new gateway server
// without restarting the daemon. The change is written to the config file
// first, so a later restart keeps it. Turning it off keeps the stored server,
// so it can be turned back on without the token again.
func (f *Fleet) SetRemote(p RemoteSettingsChange) (RemoteSettings, error) {
	f.remoteSaveMu.Lock()
	defer f.remoteSaveMu.Unlock()

	url := strings.TrimSpace(p.URL)
	token := p.Token
	ca := strings.TrimSpace(p.CA)

	f.remoteCfgMu.Lock()
	if token == "" {
		token = f.remoteToken
	}
	if url == "" {
		url = f.remoteURL
	}
	f.remoteCfgMu.Unlock()

	var client fleetBackend
	if p.Enabled {
		switch {
		case url == "":
			return f.RemoteSettings(), errors.New("启用远程模式需要填写网关地址")
		case token == "":
			return f.RemoteSettings(), errors.New("启用远程模式需要填写访问令牌")
		}
		c, err := gatewayclient.Open(gatewayclient.Options{URL: url, Token: token, CA: ca})
		if err != nil {
			return f.RemoteSettings(), err
		}
		client = c
	}
	// Persist before applying: a daemon that stops right after this answers
	// still comes back with the same setting.
	if err := config.SaveRemote(f.cfgPath, config.RemoteFile{
		Enabled: p.Enabled, URL: url, Token: token, CA: ca,
	}); err != nil {
		return f.RemoteSettings(), fmt.Errorf("写入配置: %w", err)
	}

	f.remoteCfgMu.Lock()
	oldScope := f.remoteCacheScope()
	f.remote, f.remoteErr, f.remoteOn = client, nil, p.Enabled
	f.remoteRejected = false
	f.remoteURL, f.remoteToken, f.remoteCA = url, token, ca
	f.remoteGen++
	newScope := f.remoteCacheScope()
	if oldScope != newScope && f.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = f.db.KeepClientCacheScope(ctx, newScope)
		cancel()
	}

	// The rows belong to the server that was just replaced.
	f.remoteMu.Lock()
	f.remoteRows, f.remoteGroups = nil, nil
	f.remoteListErr, f.remoteSynced, f.remoteSyncing = nil, false, false
	f.remoteAt = time.Time{}
	f.remoteMu.Unlock()
	f.remoteCfgMu.Unlock()

	// A remote route now points nowhere; drop it so a read says so instead of
	// asking the new server about the old one's sessions.
	f.mu.Lock()
	for key, r := range f.routes {
		if r.kind == fleetRemote {
			delete(f.routes, key)
			delete(f.rows, key)
		}
	}
	f.mu.Unlock()
	f.transcriptsMu.Lock()
	f.transcripts = nil
	f.transcriptsMu.Unlock()

	// Watchers of remote transcripts cannot continue across the change.
	f.gwWatchMu.Lock()
	changed := errors.New("远程模式已更改")
	for _, w := range f.gwWatches {
		w.err = changed
		for ch := range w.subs {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
	f.gwWatches = map[string]*remoteWatch{}
	f.gwWatchMu.Unlock()

	// Closing the push connection makes the watch loop reconnect with the new
	// client, or wait when remote mode is now off.
	f.gwMu.Lock()
	conn := f.gwConn
	f.gwMu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	f.wakeGateway()
	f.inventoryVersion.Add(1)
	f.remoteFeed.wake()
	return f.RemoteSettings(), nil
}

// wakeGateway asks watchGateway to look at the remote settings again.
func (f *Fleet) wakeGateway() {
	select {
	case f.gwWake <- struct{}{}:
	default:
	}
}

// waitGatewayChange blocks until remote mode is reconfigured or ctx ends. It
// reports false when ctx ended.
func (f *Fleet) waitGatewayChange(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-f.gwWake:
		return true
	}
}
