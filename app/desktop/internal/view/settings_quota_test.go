package view

import (
	"context"
	"errors"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

func TestSettingsQuotaOverview(t *testing.T) {
	src := newFakeSource(t)
	ready := make(chan struct{}, 1)
	src.quotaReady = ready
	app := New(src)
	app.refreshSettingsQuotas()
	ready <- struct{}{}
	app.watching.Wait()
	localChecked := app.settingsQuotas[""].lastSuccess
	localTimeLabel := "上次成功刷新 " + quotaRefreshTime(localChecked)
	app.settings = &settingsState{machines: []model.Machine{
		{Name: "macbook", Local: true, Online: true},
		{Name: "linuxbox", Online: true},
	}}
	window := ui.NewTester(app.settingsQuotaOverview, 900, 600)
	window.Frame()
	for _, label := range []string{"订阅额度", "Claude Code", "32% 已用", "68% 剩余", "重置 11:39", localTimeLabel} {
		if !window.HasText(label) {
			t.Fatalf("quota section missing %q: %v", label, window.Texts())
		}
	}
	if err := window.Click("刷新额度"); err != nil {
		t.Fatal(err)
	}
	window.Frame()
	if !window.HasText("68% 剩余") || !window.HasText(localTimeLabel) {
		t.Fatalf("refresh hid the cached quota: %v", window.Texts())
	}
	app.refreshSettingsQuotas()
	ready <- struct{}{}
	app.watching.Wait()
	window.Frame()
	if !app.settingsQuotas[""].lastSuccess.After(localChecked) {
		t.Fatal("successful manual refresh did not advance the timestamp")
	}
	if err := window.Click("本机"); err != nil {
		t.Fatal(err)
	}
	window.Frame()
	if err := window.Click("linuxbox"); err != nil {
		t.Fatal(err)
	}
	window.Frame()
	ready <- struct{}{}
	app.watching.Wait()
	window.Frame()
	if !window.HasText("Claude Code (linuxbox)") {
		t.Fatalf("remote account quota not shown: %v", window.Texts())
	}
	app.settings = &settingsState{}
	window.Frame()
	if !window.HasText("Claude Code") || window.HasText("Claude Code (linuxbox)") {
		t.Fatalf("reopening settings did not reuse the local cache: %v", window.Texts())
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	want := []quotaCall{{engine: "claude"}, {engine: "claude"}, {engine: "claude", machine: "linuxbox"}}
	if len(src.quotaCalls) != len(want) {
		t.Fatalf("quota queries = %+v, want %+v", src.quotaCalls, want)
	}
	for i, call := range src.quotaCalls {
		if call != want[i] {
			t.Fatalf("quota queries = %+v, want %+v", src.quotaCalls, want)
		}
	}
}

type failingQuotaSource struct {
	*fakeSource
	fail bool
}

func (s *failingQuotaSource) Quota(ctx context.Context, engineID, machine string) (source.AgentQuota, error) {
	if s.fail {
		return source.AgentQuota{}, errors.New("暂时读不到额度")
	}
	return s.fakeSource.Quota(ctx, engineID, machine)
}

func TestSettingsQuotaRefreshKeepsLastReportOnFailure(t *testing.T) {
	src := &failingQuotaSource{fakeSource: newFakeSource(t)}
	app := New(src)
	app.refreshSettingsQuotas()
	app.watching.Wait()
	lastSuccess := app.settingsQuotas[""].lastSuccess
	timeLabel := quotaRefreshTime(lastSuccess)

	src.fail = true
	app.refreshSettingsQuotas()
	app.watching.Wait()
	app.settings = &settingsState{}
	window := ui.NewTester(app.settingsQuotaOverview, 900, 600)
	window.Frame()
	if !window.HasText("68% 剩余") || !window.HasText("部分额度刷新失败，保留上次结果") ||
		!window.HasText("上次成功刷新 "+timeLabel) || !window.HasText("沿用 "+timeLabel) ||
		!app.settingsQuotas[""].lastSuccess.Equal(lastSuccess) {
		t.Fatalf("failed refresh lost the previous result or its status: %v", window.Texts())
	}

	src.fail = false
	app.refreshSettingsQuotas()
	app.watching.Wait()
	window.Frame()
	if !window.HasText("68% 剩余") || window.HasText("部分额度刷新失败，保留上次结果") {
		t.Fatalf("successful refresh did not clear the previous failure: %v", window.Texts())
	}
}
