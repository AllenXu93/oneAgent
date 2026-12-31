//go:build darwin || linux

package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AllenXu93/oneAgent/internal/assistantlocal"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
)

func assistantResources() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	dir := filepath.Dir(exe)
	switch filepath.Base(dir) {
	case "MacOS":
		return filepath.Join(dir, "../Resources/assistant")
	case "bin":
		return filepath.Join(dir, "../assistant")
	}
	return ""
}

type assistantHost struct {
	d                                               *daemon
	ctx                                             context.Context
	stop                                            context.CancelFunc
	wg                                              sync.WaitGroup
	id, nonce, dir, socket, daemonSocket, resources string
	activate                                        chan struct{}
	once                                            sync.Once
	mu                                              sync.Mutex
	share                                           string
	wake                                            chan struct{}
	connected                                       atomic.Bool
}

func (d *daemon) newAssistantHost(parent context.Context, resources string) (*assistantHost, error) {
	if resources == "" {
		return nil, nil
	}
	version, err := os.ReadFile(filepath.Join(resources, "version"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !strings.HasPrefix(string(version), "assistant.v1 ") {
		return nil, errors.New("助理运行时版本不兼容")
	}
	for _, name := range []string{"node", "src/main.mjs", "skills/oneagent/SKILL.md"} {
		if st, err := os.Stat(filepath.Join(resources, name)); err != nil || !st.Mode().IsRegular() {
			return nil, errors.New("助理安装包不完整")
		}
	}
	dir := filepath.Join(d.root, "assistant")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("请检查助理数据目录权限")
	}
	identity := filepath.Join(dir, "identity")
	key, err := os.ReadFile(identity)
	if os.IsNotExist(err) {
		key = []byte(rand.Text() + rand.Text())
		err = os.WriteFile(identity, key, 0600)
	}
	if err != nil || len(key) < 32 {
		return nil, errors.New("无法读取助理宿主身份")
	}
	socket, err := d.sessions.DaemonSocket()
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(parent)
	h := &assistantHost{d: d, ctx: ctx, stop: stop, id: gatewayapi.AssistantHostID(string(key)), nonce: string(key), resources: resources, dir: dir, daemonSocket: socket, socket: filepath.Join(filepath.Dir(socket), "bot.sock"), activate: make(chan struct{}), wake: make(chan struct{}, 1)}
	if shared, err := os.ReadFile(filepath.Join(dir, "share")); err == nil {
		h.share = string(shared)
	}
	if _, err = os.Stat(filepath.Join(dir, "data", "assistant", "threads.sqlite")); err == nil {
		h.start()
	}
	h.wg.Go(h.supervise)
	h.wg.Go(h.relay)
	return h, nil
}

func (h *assistantHost) close() { h.stop(); h.wg.Wait() }
func (h *assistantHost) start() { h.once.Do(func() { close(h.activate) }) }
func (h *assistantHost) supervise() {
	select {
	case <-h.ctx.Done():
		return
	case <-h.activate:
	}
	delay := time.Second
	for h.ctx.Err() == nil {
		begin := time.Now()
		cmd := exec.CommandContext(h.ctx, filepath.Join(h.resources, "node"), filepath.Join(h.resources, "src/main.mjs"))
		cmd.Dir = h.dir
		cmd.Env = []string{"HOME=" + h.dir, "PATH=/usr/bin:/bin", "BOT_OWNER=" + assistantlocal.Owner, "BOT_ASSISTANT_SOCKET=" + h.socket, "BOT_DAEMON_SOCKET=" + h.daemonSocket}
		// Only the explicitly granted Issue reader needs the login user's home.
		if home, err := os.UserHomeDir(); err == nil {
			cmd.Env = append(cmd.Env, "BOT_ISSUE_HOME="+home)
		}
		// A pipe also reaches EOF on an unclean daemon exit. No inherited keys.
		pipe, err := cmd.StdinPipe()
		if err == nil {
			err = cmd.Run()
			pipe.Close()
		}
		if h.ctx.Err() != nil {
			return
		}
		if time.Since(begin) > time.Minute {
			delay = time.Second
		}
		fmt.Fprintf(h.d.log, "assistant stopped (%v), retrying in %s\n", err, delay)
		select {
		case <-h.ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(30*time.Second, delay*2)
	}
}

func emptyAssistant() gatewayapi.AssistantSnapshot {
	return gatewayapi.AssistantSnapshot{Threads: []gatewayapi.AssistantThread{}, Messages: []gatewayapi.AssistantMessage{}}
}

func (h *assistantHost) info() gatewayapi.AssistantHost {
	_, _, shared := h.route()
	return gatewayapi.AssistantHost{ID: h.id, Machine: h.d.cfg.Machine, Local: true, Shared: shared, Connected: h.connected.Load()}
}

func (h *assistantHost) call(ctx context.Context, p gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error) {
	out := emptyAssistant()
	if p.HostID != h.id {
		return out, errors.New("目标机器不匹配")
	}
	switch p.Op {
	case "notifications":
		select {
		case <-h.activate:
		default:
			host := h.info()
			out.Host = &host
			return out, nil
		}
	case "directories":
		page, err := h.d.directoryPage(ctx, p.CWD, p.Cursor)
		host := h.info()
		out.Host = &host
		out.Directory = &page
		return out, err
	case "share":
		_, scope, _ := h.route()
		if !p.Share {
			scope = ""
		} else if scope == "" {
			return out, errors.New("请先连接已授权的 Gateway")
		}
		h.mu.Lock()
		err := os.WriteFile(filepath.Join(h.dir, "share"), []byte(scope), 0600)
		if err == nil {
			h.share = scope
		}
		h.mu.Unlock()
		if err != nil {
			return out, errors.New("无法保存共享授权")
		}
		select {
		case h.wake <- struct{}{}:
		default:
		}
		p.Op = "list"
	case "create":
		if p.CWD != "" {
			if err := h.d.validateAssistantDirectory(p.CWD); err != nil {
				return out, err
			}
		}
	}
	h.start()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		if conn, err := net.DialTimeout("unix", h.socket, 150*time.Millisecond); err == nil {
			conn.Close()
			break
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-h.ctx.Done():
			return out, errors.New("助理已停止")
		case <-deadline.C:
			return out, errors.New("助理启动超时，请检查安装包")
		case <-time.After(40 * time.Millisecond):
		}
	}
	out, err := assistantlocal.Call(ctx, h.socket, p)
	host := h.info()
	host.Ready = out.Enabled && out.ModelReady
	host.Model = out.Model
	out.Host = &host
	return out, err
}

// Bind opt-in to the actual Gateway credential. Changing connections must
// never expose a local assistant library to another owner.
func (h *assistantHost) route() (*gatewayclient.Client, string, bool) {
	f := h.d.fleet
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	c, ok := f.remote.(*gatewayclient.Client)
	if !ok || !f.remoteOn || f.remoteRejected || strings.TrimSpace(f.remoteToken) == "" {
		return nil, "", false
	}
	scope := fmt.Sprintf("%x", sha256.Sum256([]byte(f.remoteURL+"\x00"+f.remoteToken+"\x00"+f.remoteCA)))
	h.mu.Lock()
	defer h.mu.Unlock()
	return c, scope, h.share == scope
}

func (h *assistantHost) relay() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var current string
	var cancel context.CancelFunc
	var done <-chan struct{}
	defer func() {
		if cancel != nil {
			cancel()
			<-done
		}
	}()
	var retry time.Time
	for {
		client, scope, on := h.route()
		if cancel != nil && (!on || scope != current) {
			cancel()
			<-done
			cancel = nil
			done = nil
		}
		if on && cancel == nil && time.Now().After(retry) {
			current = scope
			cancel, done = h.startRelay(client, scope)
		}
		select {
		case <-h.ctx.Done():
			return
		case <-tick.C:
		case <-h.wake:
			retry = time.Time{}
		case <-done:
			cancel()
			cancel = nil
			done = nil
			retry = time.Now().Add(5 * time.Second)
		}
	}
}

func (h *assistantHost) startRelay(client *gatewayclient.Client, scope string) (context.CancelFunc, <-chan struct{}) {
	ctx, cancel := context.WithCancel(h.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer h.connected.Store(false)
		hello := gatewayapi.AssistantHello{Nonce: h.nonce, Machine: h.d.cfg.Machine}
		_ = client.ServeAssistant(ctx, hello, func(ctx context.Context, p gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error) {
			if c, key, ok := h.route(); !ok || key != scope || c != client || !p.RemoteAllowed() {
				return emptyAssistant(), errors.New("共享权限已失效")
			}
			return h.call(ctx, p)
		}, func() { h.connected.Store(true) })
	}()
	return cancel, done
}
