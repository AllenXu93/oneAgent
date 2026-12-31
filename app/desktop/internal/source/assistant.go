package source

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/localassistant"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
)

func (s *Sessions) Assistant(ctx context.Context, p gatewayapi.AssistantRequest) (out gatewayapi.AssistantSnapshot, err error) {
	if localassistant.Bundled() {
		cfg, err := config.Load("")
		if err != nil || !cfg.RemoteEnabled() || cfg.Remote.Token == "" {
			return out, errors.New("请先在远程设置中连接 Gateway")
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return out, err
		}
		return localassistant.Call(ctx, localassistant.Paths(home, cfg.Remote.GatewayRoute).Socket, p)
	}
	client, ok := s.conversations.(interface {
		Assistant(context.Context, gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error)
	})
	if !ok {
		return out, errors.New("当前 daemon 不支持助理")
	}
	return client.Assistant(ctx, p)
}

// Only the desktop may opt into replacing the login service. Never accept
// a path or service-management operation from the relay.
func bundledDaemon() string {
	exe, err := os.Executable()
	if err != nil || runtime.GOOS != "darwin" || filepath.Base(filepath.Dir(exe)) != "MacOS" {
		return ""
	}
	resources := filepath.Join(filepath.Dir(exe), "../Resources")
	if _, err = os.Stat(filepath.Join(resources, "assistant", "version")); err != nil {
		return ""
	}
	return filepath.Join(resources, "bin", "oneagent")
}

func (s *Sessions) AssistantLoginAvailable() bool {
	cli := bundledDaemon()
	if cli == "" {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	plist, err := os.ReadFile(filepath.Join(home, "Library/LaunchAgents/com.allenxu.oneagent.daemon.plist"))
	var path bytes.Buffer
	_ = xml.EscapeText(&path, []byte(cli))
	return err != nil || !bytes.Contains(plist, []byte("<string>"+path.String()+"</string>"))
}

func (s *Sessions) InstallAssistantLogin(ctx context.Context) error {
	cli := bundledDaemon()
	if cli == "" {
		return errors.New("未找到随包 daemon")
	}
	if err := exec.CommandContext(ctx, cli, "daemon", "install").Run(); err != nil {
		return errors.New("启用登录服务失败，请检查系统的登录项权限")
	}
	for ctx.Err() == nil {
		list, err := s.Assistant(ctx, gatewayapi.AssistantRequest{Op: "hosts"})
		if err == nil && len(list.Hosts) > 0 && list.Hosts[0].Local {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return ctx.Err()
}
