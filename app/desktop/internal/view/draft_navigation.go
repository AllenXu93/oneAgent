package view

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
)

// A draft carries its destination, including the original branch point. Only
// a generic new-conversation action resumes it automatically. Explicit destinations
// and /new always start clean, even when they happen to use the same path.
func (a *App) leaveNewChat() {
	nc := a.newChat
	if nc == nil {
		return
	}
	a.newChat = nil
	nc.cancelWaiting()
	if !nc.sending && (nc.Draft != "" || len(nc.Attachments) != 0) {
		a.newDrafts = append(a.newDrafts, nc)
	}
}

func (a *App) sidebarNewChat() {
	machine := a.homeMachine
	if machine == homeLocal {
		machine = ""
	}
	if a.newChat == nil {
		for i := len(a.newDrafts) - 1; i >= 0; i-- {
			nc := a.newDrafts[i]
			if nc.Machine == machine && nc.forkKey == "" && nc.forkFrom == "" && nc.taskSource.Key == "" && !nc.follow {
				a.resumeNewChat(i)
				return
			}
		}
	}
	a.openNewChatMachine("", machine)
}

func (a *App) resumeNewChat(i int) {
	nc := a.newDrafts[i]
	a.newDrafts = slices.Delete(a.newDrafts, i, i+1)
	nc.focus, nc.restored = true, true
	if nc.Machine != "" {
		nc.enginesDirty = true
	}
	a.showNewChat(nc)
}

// Saved drafts are window-local. Switching to an older draft parks the
// current one, so nothing is merged across machines or fork targets.
func (a *App) newDraftPicker(c *ui.Context) {
	if len(a.newDrafts) == 0 {
		return
	}
	button := ui.Button(c, fmt.Sprintf("草稿 · %d", len(a.newDrafts))).FontSize(12)
	var opts []pickOption
	if button.Clicked() || a.pickOpen == "new-drafts" {
		for i := len(a.newDrafts) - 1; i >= 0; i-- {
			nc := a.newDrafts[i]
			label := oneLine(nc.Draft, 40)
			if strings.TrimSpace(label) == "" {
				label = fmt.Sprintf("附件 · %d", len(nc.Attachments))
			}
			machine := nc.Machine
			if machine == "" {
				machine = "本机"
			}
			if nc.forkFrom != "" || nc.forkKey != "" {
				machine = "分支 · " + machine
			}
			opts = append(opts, pickOption{label: label, value: strconv.Itoa(i), note: machine + " · " + shortPath(nc.Dir), tip: nc.Dir})
		}
	}
	a.pickOpenOn(c, button, "new-drafts", pickSpec{min: 240, max: 480, sections: []pickSection{{title: "恢复未发送的对话", options: opts}}}, func(v string) {
		if i, err := strconv.Atoi(v); err == nil && i >= 0 && i < len(a.newDrafts) {
			a.resumeNewChat(i)
		}
	})
}
