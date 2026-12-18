package view

import (
	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

type sessionSpeedPrefs interface {
	SessionSpeed(key string) string
	SetSessionSpeed(key, speed string) error
}

func (a *App) sessionSpeedOptions(s model.Session) (sessionSpeedPrefs, source.EngineInfo, bool) {
	prefs, ok := a.src.(sessionSpeedPrefs)
	info, found := a.engineInfo(s.Engine)
	return prefs, info, ok && found && s.Engine == "codex"
}

func hasFastSpeed(info source.EngineInfo, modelID string) bool {
	if info.ID != "codex" || len(info.FastModels) == 0 {
		return false
	}
	if modelID == "" {
		modelID = info.DefaultModel
	}
	return modelID != "" && contains(info.FastModels, modelID)
}

func codexSpeed(info source.EngineInfo, modelID, speed string) string {
	if hasFastSpeed(info, modelID) && (speed == engine.CodexStandard || speed == engine.CodexFast) {
		return speed
	}
	return ""
}

func speedLabel(speed string) string {
	switch speed {
	case engine.CodexFast:
		return "Fast"
	case engine.CodexStandard:
		return "标准"
	default:
		return "跟随 CLI"
	}
}

func (a *App) sessionSpeedChip(c *ui.Context, s model.Session) {
	if a.shellAt(s.Key) != nil {
		return
	}
	prefs, info, ok := a.sessionSpeedOptions(s)
	if !ok {
		return
	}
	a.fastToggleButton(c, "speed", info, a.composerModel(), prefs.SessionSpeed(s.Key), func(v string) {
		if err := prefs.SetSessionSpeed(s.Key, v); err != nil {
			a.sendErr = "保存会话速度失败：" + err.Error()
		}
	})
}

// fastToggleButton is the unified composer's one-click Codex Fast mode toggle.
// It matches the 32pt large picker trigger height and derives its active amber
// styling from the current theme's warning token so Light, Dark and Paper stay
// consistent.
func (a *App) fastToggleButton(c *ui.Context, id string, info source.EngineInfo, modelID, speed string, onChange func(string)) {
	if !hasFastSpeed(info, modelID) {
		return
	}
	t := c.Theme()
	active := codexSpeed(info, modelID, speed) == engine.CodexFast
	compact := a.composerPaneWidth(c) < 620

	padX, gap, fontSize, iconSize := float32(11), float32(5), float32(13), float32(13)
	if compact {
		padX, gap, fontSize, iconSize = 8, 4, 12.5, 12
	}

	tip := "标准速度。点击开启 Fast"
	if speed == "" {
		tip = "跟随 Codex CLI 的速度设置。点击指定 Fast"
	} else if active {
		tip = "Fast 已开启。点击切回标准速度"
	}
	bg, border, fg := t.Surface, t.Border, t.TextMuted
	mark := boltOutlineMark
	weight := 500
	if active {
		alpha := float32(0.11)
		if t.Dark {
			alpha = 0.16
		}
		bg = tint(t.Warning, alpha)
		border = tint(t.Warning, 0.48)
		fg = t.Warning
		if !t.Dark {
			fg = t.Warning.Mix(t.Text, 0.22)
		}
		mark = boltSolidMark
		weight = 600
	}

	c.Key(id)
	btn := ui.Row(c).Height(32).Padding(0, padX).Gap(gap).AlignItems(ui.Center).
		Radius(8).Border(1, border).Background(bg).
		Role(ui.RoleButton).Label("Fast").Selected(active).Tooltip(tip)
	if btn.Hovered() {
		if active {
			btn.Background(tint(t.Warning, 0.18))
		} else {
			btn.Background(t.SurfaceHover)
		}
	}
	btn.Children(func() {
		ui.Icon(c, mark).Size(iconSize, iconSize).TextColor(fg)
		ui.Text(c, "Fast").FontSize(fontSize).FontWeight(weight).TextColor(fg).SingleLine()
	})
	if btn.Clicked() {
		if active {
			onChange(engine.CodexStandard)
		} else {
			onChange(engine.CodexFast)
		}
	}
	btn.ContextMenu(func(m *ui.Menu) {
		if m.Item("跟随 Codex 默认").Chosen() {
			onChange("")
		}
		if m.Item("标准模式").Chosen() {
			onChange(engine.CodexStandard)
		}
		if m.Item("Fast 模式").Chosen() {
			onChange(engine.CodexFast)
		}
	})
}
