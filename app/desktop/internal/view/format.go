package view

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/resources"
	"github.com/AllenXu93/oneAgent/pkg/pricing"
	"github.com/egoist/mygo/ui"
)

// usd formats an estimate with enough digits to be useful below a cent.
func usd(v float64) string {
	switch {
	case v <= 0:
		return "$0.00"
	case v < 0.01:
		return fmt.Sprintf("$%.5f", v)
	case v < 1:
		return fmt.Sprintf("$%.4f", v)
	default:
		return fmt.Sprintf("$%.2f", v)
	}
}

// tokenCount formats a token count compactly.
func tokenCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 10_000:
		return fmt.Sprintf("%.0fk", float64(n)/1_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// compactLabel is the one line a compaction leaves in the conversation.
func compactLabel(b *model.Block) string {
	if b.TokensBefore > 0 && b.TokensAfter > 0 {
		return "上下文已压缩 · " + tokenCount(b.TokensBefore) + " → " + tokenCount(b.TokensAfter) + " tokens"
	}
	return "上下文已压缩"
}

func tokenLine(c model.CostSummary) string {
	line := fmt.Sprintf("in %s · out %s · cache %s",
		tokenCount(c.Input), tokenCount(c.Output), tokenCount(c.CacheRead+c.CacheWrite))
	if rate, ok := cacheHitRate(c); ok {
		line += " · 命中 " + percentLabel(rate)
	}
	return line
}

// cacheHitRate is the share of prompt tokens served from the cache: cache
// reads over everything the model had to read, meaning the uncached input
// plus the cache reads and writes. False when no prompt tokens were recorded.
func cacheHitRate(c model.CostSummary) (float64, bool) {
	prompt := c.Input + c.CacheRead + c.CacheWrite
	if prompt <= 0 {
		return 0, false
	}
	return float64(c.CacheRead) / float64(prompt), true
}

// costLabel is the one-line estimate, or says why it is not a number.
func costLabel(c model.CostSummary) string {
	if c.CostUSD <= 0 && len(c.Unpriced) > 0 {
		return "未定价: " + strings.Join(c.Unpriced, ", ")
	}
	return "估算 " + usd(c.CostUSD)
}

// estimate is the header's estimate: a priced total, or "未定价" when every
// call lacks a rate row.
func estimate(c model.CostSummary) string {
	if c.CostUSD <= 0 && len(c.Unpriced) > 0 {
		return "未定价"
	}
	return "估算 " + usd(c.CostUSD)
}

// costShort is the sidebar's price: the money, or "?" when there is no rate
// row at all.
func costShort(c model.CostSummary) string {
	if c.CostUSD <= 0 && len(c.Unpriced) > 0 {
		return "?"
	}
	return usd(c.CostUSD)
}

func relative(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小时前", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%d 天前", int(d.Hours()/24))
	default:
		return t.Local().Format("2006-01-02")
	}
}

func shortPath(p string) string {
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+string(os.PathSeparator)) {
			return "~" + strings.TrimPrefix(p, home)
		}
	}
	return p
}

// Use the product name even in controls that otherwise show CLI identifiers.
func engineDisplayID(id string) string {
	if id == "agy" {
		return engineLabel(id)
	}
	return id
}

func engineLabel(engine string) string {
	switch engine {
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case "pi":
		return "Pi"
	case "agy":
		return "Antigravity"
	case "":
		return "unknown"
	default:
		return strings.ToUpper(engine[:1]) + engine[1:]
	}
}

func engineColor(t *ui.Theme, engine string) ui.Color {
	// Distinct hues that stay readable on both themes, with the muted text
	// color for an engine we do not know.
	switch engine {
	case "claude":
		return ui.RGB(196, 112, 67)
	case "codex":
		return ui.RGB(74, 146, 110)
	case "pi":
		return ui.RGB(102, 118, 200)
	case "agy":
		return ui.RGB(186, 148, 54)
	case "grok":
		return ui.RGB(70, 70, 78)
	default:
		return t.TextMuted
	}
}

// A row leads with the CLI's own app icon, so the speaker is read before the
// title. resources.EngineIcon holds the images; an engine without one falls
// back to the terminal mark.

// folderMark is a plain directory in the sidebar.
var folderMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" stroke-linecap="round" d="M3 6.5A1.5 1.5 0 0 1 4.5 5h4L10.5 7h9A1.5 1.5 0 0 1 21 8.5v9A1.5 1.5 0 0 1 19.5 19h-15A1.5 1.5 0 0 1 3 17.5Z"/>
</svg>`))

// infoMark unfolds the session's facts — model, usage, directory — under
// the one-line header.
var infoMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<circle cx="12" cy="12" r="8.5" fill="none" stroke="currentColor" stroke-width="1.8"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" d="M12 11v5"/>
<circle cx="12" cy="7.6" r="1.3" fill="currentColor"/>
</svg>`))

// machineMark heads a machine's own tree in the remote view.
var machineMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<rect x="3" y="4.5" width="18" height="12" rx="1.8" fill="none" stroke="currentColor" stroke-width="1.8"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" d="M8 20h8M12 16.5V20"/>
</svg>`))

var activityMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<circle cx="12" cy="12" r="8.5" fill="none" stroke="currentColor" stroke-width="1.8"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" d="M12 7.5V12l3 2"/>
</svg>`))

var filterMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" d="M3.5 5.5h17l-6.5 7v5.2l-4 1.8v-7Z"/>
</svg>`))

// workspaceMark marks a directory the user has named a workspace.
var workspaceMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" stroke-linecap="round" d="M12 3l9 4.5-9 4.5L3 7.5 12 3Z"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" stroke-linecap="round" d="M3 12l9 4.5 9-4.5M3 16.5L12 21l9-4.5"/>
</svg>`))

// resultsMark heads the in-conversation entry to a turn's outputs.
var resultsMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" stroke-linecap="round" d="M21 8.5 12 3 3 8.5v7L12 21l9-5.5v-7Z"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" stroke-linecap="round" d="M3 8.5 12 13l9-4.5M12 13v8"/>
</svg>`))

// chevronRightMark and chevronDownMark say whether a group is open. A drawn
// arrow reads the same in every font, unlike the small triangle characters.
var chevronRightMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" d="M9 5l7 7-7 7"/>
</svg>`))

var chevronDownMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" d="M5 9l7 7 7-7"/>
</svg>`))

var chevronUpMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" d="M5 15l7-7 7 7"/>
</svg>`))

// checkMark marks the chosen row of a select's panel.
var checkMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" d="M5 12.5l4.5 4.5L19 7"/>
</svg>`))

// The step marks name what a turn did between the prompt and the answer:
// a command, a search, a page, a file, an edit. They are small and all one
// color, like the activity log of the desktop clients.
var terminalMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<rect x="3" y="5" width="18" height="14" rx="2.5" fill="none" stroke="currentColor" stroke-width="1.7"/>
<path fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" d="M7 9.5l2.5 2.5L7 14.5M12.5 15H17"/>
</svg>`))

var computerMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round">
<rect x="2" y="3" width="20" height="14" rx="2.5"/><path d="M9 17v4h6v-4"/>
</svg>`))

var searchMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<circle cx="10.5" cy="10.5" r="6.5" fill="none" stroke="currentColor" stroke-width="1.8"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" d="M15.4 15.4 21 21"/>
</svg>`))

var sidebarMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<rect x="3" y="5" width="18" height="14" rx="2.5" fill="none" stroke="currentColor" stroke-width="1.7"/>
<path fill="none" stroke="currentColor" stroke-width="1.7" d="M9 5v14"/>
</svg>`))

var globeMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<circle cx="12" cy="12" r="9" fill="none" stroke="currentColor" stroke-width="1.7"/>
<path fill="none" stroke="currentColor" stroke-width="1.7" d="M3 12h18M12 3c3.4 3.4 3.4 14.6 0 18M12 3c-3.4 3.4-3.4 14.6 0 18"/>
</svg>`))

var fileMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.7" stroke-linejoin="round" d="M6 2.8h7l5 5V21H6Z"/>
<path fill="none" stroke="currentColor" stroke-width="1.7" stroke-linejoin="round" d="M13 2.8V7.8h5"/>
</svg>`))

var filePublishMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" d="M6 2.8h7l5 5V21H6Z M13 2.8v5h5 M12 17.8v-6 m-2.8 2.8 2.8-2.8 2.8 2.8"/>
</svg>`))

var pencilMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.7" stroke-linejoin="round" d="M4 20l1-4L16.5 4.5a2.1 2.1 0 0 1 3 3L8 19l-4 1Z"/>
<path fill="none" stroke="currentColor" stroke-width="1.7" d="M14.5 6.5l3 3"/>
</svg>`))

var listMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" d="M9 6h11M9 12h11M9 18h11"/>
<circle cx="4.6" cy="6" r="1.4" fill="currentColor"/>
<circle cx="4.6" cy="12" r="1.4" fill="currentColor"/>
<circle cx="4.6" cy="18" r="1.4" fill="currentColor"/>
</svg>`))

var dotMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<circle cx="12" cy="12" r="4" fill="currentColor"/>
</svg>`))

// pinMark sits before a pinned row's status.
var pinMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="currentColor" d="M8 2.5h8l-1.3 5.4L18 11v2.5H6V11l3.3-3.1L8 2.5Z"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" d="M12 13.5V21"/>
</svg>`))

// gearMark opens the settings page from the sidebar footer.
var gearMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<circle cx="12" cy="12" r="3" fill="none" stroke="currentColor" stroke-width="1.8"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" d="M12 2.5l1.3 2.6 2.9-.5 1.3 2.6 2.6 1.3-.5 2.9 2.6 1.3-2.6 1.3.5 2.9-2.6 1.3-1.3 2.6-2.9-.5L12 21.5l-1.3-2.6-2.9.5-1.3-2.6-2.6-1.3.5-2.9L1.8 12l2.6-1.3-.5-2.9 2.6-1.3 1.3-2.6 2.9.5L12 2.5Z"/>
</svg>`))

// usageMark heads the usage section: three bars, the shortest first.
var usageMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" d="M5 20V13M12 20V5M19 20V9"/>
</svg>`))

// backMark leaves settings and returns to the session list.
var backMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" d="M19 12H5M11 6l-6 6 6 6"/>
</svg>`))

// watchMark heads a session notification in the conversation.
var watchMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" d="M6 9.5a6 6 0 0 1 12 0c0 5 1.8 6.5 1.8 6.5H4.2S6 14.5 6 9.5Z"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" d="M10 19.5a2.2 2.2 0 0 0 4 0"/>
</svg>`))

// copyMark is the message action that puts its text on the clipboard.
var copyMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<rect x="9" y="9" width="12" height="12" rx="2.2" fill="none" stroke="currentColor" stroke-width="1.9"/>
<path fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" d="M5.5 15H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h8a2 2 0 0 1 2 2v.5"/>
</svg>`))

// bookmarkMark is the session's bookmarks: a ribbon, not the follow star.
var bookmarkMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" d="M6.5 3.5h11a1.5 1.5 0 0 1 1.5 1.5v15.5l-7-4.2-7 4.2V5a1.5 1.5 0 0 1 1.5-1.5z"/>
</svg>`))

// externalMark opens what a pane shows in an external window, like the
// terminal's handoff to the desktop terminal.
var externalMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" d="M14 4h6v6M20 4l-9 9M19 14v5a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2h5"/>
</svg>`))

// xMark closes a panel, like the terminal's.
var xMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" d="M6 6l12 12M18 6L6 18"/>
</svg>`))

// branchMark is the message action that starts a new session from a prompt.
var branchMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<circle cx="6" cy="18" r="2.6" fill="none" stroke="currentColor" stroke-width="1.9"/>
<circle cx="18" cy="6" r="2.6" fill="none" stroke="currentColor" stroke-width="1.9"/>
<path fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" d="M6 3v12M18 9a9 9 0 0 1-9 9"/>
</svg>`))

// plusMark is the composer's attachment action and a directory's new
// conversation.
var plusMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" d="M12 5v14M5 12h14"/>
</svg>`))

// imageMark identifies image assets in results.
var imageMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<rect x="3.5" y="4.5" width="17" height="15" rx="2.5" fill="none" stroke="currentColor" stroke-width="1.8"/>
<circle cx="9" cy="10" r="1.6" fill="currentColor"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" d="M4.5 17l4.8-4.8a1.2 1.2 0 0 1 1.7 0l2.8 2.8 2.2-2.2a1.2 1.2 0 0 1 1.7 0l2.8 2.8"/>
</svg>`))

// moreMark is a directory row's menu button.
var moreMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<circle cx="5" cy="12" r="1.9" fill="currentColor"/>
<circle cx="12" cy="12" r="1.9" fill="currentColor"/>
<circle cx="19" cy="12" r="1.9" fill="currentColor"/>
</svg>`))

// arrowUpMark is the send action.
var arrowUpMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2.3" stroke-linecap="round" stroke-linejoin="round" d="M12 19V5M5.5 11.5 12 5l6.5 6.5"/>
</svg>`))

// stopMark takes the send button's place while a turn runs and the composer
// is empty.
var stopMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<rect x="6" y="6" width="12" height="12" rx="2.5" fill="currentColor"/>
</svg>`))

// sunMark and moonMark show the window's appearance: the sun for the light
// window, the moon for the dark one.
var sunMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<circle cx="12" cy="12" r="4" fill="none" stroke="currentColor" stroke-width="1.8"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" d="M12 2.5V5M12 19v2.5M2.5 12H5M19 12h2.5M5 5l1.8 1.8M17.2 17.2 19 19M19 5l-1.8 1.8M6.8 17.2 5 19"/>
</svg>`))

var moonMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" d="M20.5 14.3A8.7 8.7 0 0 1 9.7 3.5a8.8 8.8 0 1 0 10.8 10.8Z"/>
</svg>`))

// boltOutlineMark and boltSolidMark show Codex Fast mode off and on.
var boltOutlineMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.9" stroke-linejoin="round" d="M13.6 2.5L4.8 13.6h6.1l-.9 7.9 8.8-11.1h-6.1l.9-7.9Z"/>
</svg>`))

var boltSolidMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="currentColor" d="M13.6 2.5L4.8 13.6h6.1l-.9 7.9 8.8-11.1h-6.1l.9-7.9Z"/>
</svg>`))

// refreshMark rereads the session stores.
var refreshMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" d="M20 12a8 8 0 1 1-2.6-5.9"/>
<path fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" d="M20 4v4.6h-4.6"/>
</svg>`))

// archiveMark is the footer's count of archived sessions; pressing it shows
// or hides them.
var archiveMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<rect x="3.5" y="4.5" width="17" height="4" rx="1.2" fill="none" stroke="currentColor" stroke-width="1.8"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" d="M5.5 8.5v9A1.5 1.5 0 0 0 7 19h10a1.5 1.5 0 0 0 1.5-1.5v-9"/>
<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" d="M10 12.5h4"/>
</svg>`))

// trashMark deletes a queued message.
var trashMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" d="M4 7h16M9 7V4.5h6V7M6.5 7l.8 13h9.4l.8-13M10 11v5M14 11v5"/>
</svg>`))

// effortLabel is the composer's word for a reasoning effort. The engine keeps
// the protocol's names; only the window reads them in the user's language.
func effortLabel(effort string) string {
	switch effort {
	case "off":
		return "关闭"
	case "minimal":
		return "极低"
	case "low":
		return "低"
	case "medium":
		return "中"
	case "high":
		return "高"
	case "xhigh":
		return "极高"
	case "max":
		return "最高"
	default:
		return effort
	}
}

// clock is a message's time: the hour on the day it was sent, the date on any
// other day.
func clock(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	local := at.Local()
	now := time.Now()
	if local.Year() == now.Year() && local.YearDay() == now.YearDay() {
		return local.Format("15:04")
	}
	return local.Format("01-02 15:04")
}

// durationLabel is how long a turn took, as the desktop clients put it above
// the answer: "1 分钟 54 秒", not "1m54s".
func durationLabel(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Second:
		return "不到 1 秒"
	case d < time.Minute:
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	case d < time.Hour:
		minutes := int(d.Minutes())
		seconds := int(d.Seconds()) - minutes*60
		if seconds == 0 {
			return fmt.Sprintf("%d 分钟", minutes)
		}
		return fmt.Sprintf("%d 分钟 %d 秒", minutes, seconds)
	default:
		hours := int(d.Hours())
		minutes := int(d.Minutes()) - hours*60
		if minutes == 0 {
			return fmt.Sprintf("%d 小时", hours)
		}
		return fmt.Sprintf("%d 小时 %d 分钟", hours, minutes)
	}
}

// rateLabel is a model's list price per million tokens: the input, output and
// cache rates the estimate is built from. Empty for a model with no rate row.
func rateLabel(model string) string {
	r, ok := pricing.RatesAt(model, time.Now())
	if !ok {
		return ""
	}
	return fmt.Sprintf("输入 $%s/M · 输出 $%s/M · 缓存读 $%s/M · 缓存写 $%s/M",
		rateText(r.InputPerM), rateText(r.OutputPerM), rateText(r.CacheReadPerM), rateText(r.CacheWritePerM))
}

func rateText(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// turnElapsed is how long a turn ran, or has run so far. A turn with no
// recorded start shows nothing rather than a made-up duration, and a blink of
// a turn is not worth a line.
func turnElapsed(t *model.Turn, running bool) string {
	start := t.Started
	if start.IsZero() {
		start = firstBlockTime(t)
	}
	if start.IsZero() {
		return ""
	}
	end := t.Finished
	if running || end.IsZero() {
		end = lastBlockTime(t)
		if running {
			end = time.Now()
		}
	}
	if end.IsZero() || end.Before(start) {
		return ""
	}
	if d := end.Sub(start); d >= time.Second {
		return durationLabel(d)
	}
	return ""
}

func firstBlockTime(t *model.Turn) time.Time {
	for _, b := range t.Blocks {
		if !b.Time.IsZero() {
			return b.Time
		}
	}
	return time.Time{}
}

func lastBlockTime(t *model.Turn) time.Time {
	var last time.Time
	for _, b := range t.Blocks {
		if b.Time.After(last) {
			last = b.Time
		}
	}
	return last
}

// turnTitle is the hover text over a turn's status line: which turn it is, the
// model and effort behind it, how it ended, and what it cost. A running turn
// says so even though its stored status still reads as finished between calls.
func turnTitle(t *model.Turn, running bool) string {
	parts := []string{fmt.Sprintf("第 %d 轮", t.Index+1)}
	if t.Model != "" {
		parts = append(parts, t.Model)
	}
	if t.Effort != "" {
		parts = append(parts, "推理 "+effortLabel(t.Effort))
	}
	if running {
		parts = append(parts, statusLabel("in_progress", ""))
	} else if t.Status != "" {
		parts = append(parts, statusLabel(t.Status, ""))
	}
	if t.Cost.CostUSD > 0 || len(t.Cost.Unpriced) > 0 {
		parts = append(parts, costLabel(t.Cost))
	}
	return strings.Join(parts, " · ")
}

// engineAvatar is the engine's own icon at a size. The list and the detail
// header share it so a speaker is recognizable in both places; an engine with
// no icon gets the terminal mark in its color.
func engineAvatar(c *ui.Context, engine string, size float32) {
	if src := resources.EngineIcon(engine); src != nil {
		if engine == "claude" || engine == "agy" {
			ui.Image(c, src).Size(size, size).Shrink(0).Tooltip(engineLabel(engine))
		} else {
			ui.Icon(c, src).Size(size, size).Shrink(0).TextColor(c.Theme().Text).Tooltip(engineLabel(engine))
		}
		return
	}
	t := c.Theme()
	ui.Icon(c, terminalMark).Size(size, size).Shrink(0).
		TextColor(engineColor(t, engine)).Tooltip(engineLabel(engine))
}

// tint makes a quiet background from a color, for badges and bubbles.
func tint(c ui.Color, alpha float32) ui.Color {
	return ui.RGBA(c.R, c.G, c.B, alpha)
}

// badge is a small rounded label: an engine, a model, a state. The tinted
// background keeps it readable without shouting like the accent does.
func badge(c *ui.Context, label string, fg, bg ui.Color) ui.Element {
	return ui.Text(c, label).FontSize(9.5).FontWeight(600).TextColor(fg).
		Padding(2, 7).Radius(6).Background(bg)
}

// runningStatus is a session whose turn is still being worked on. The list
// draws these as a spinner, not a dot: a dot reads as an outcome, and a
// coloured one cannot say that work is still going on.
func runningStatus(status string) bool {
	switch status {
	case "running", "in_progress", "working", "starting", "active":
		return true
	}
	return false
}

func statusColor(t *ui.Theme, status string) ui.Color {
	// Green is an answer that arrived: the agent replied and the turn is
	// over. Yellow is work in flight, and amber and red are turns that
	// stopped short; a cancelled one has no colour of its own.
	switch status {
	case "completed", "done", "idle":
		return t.Success
	case "running", "in_progress", "working", "starting", "active":
		return t.Warning
	case "failed", "error":
		return t.Danger
	case "incomplete", "held", "waiting", "blocked", "interrupted":
		return t.Warning
	default:
		return t.TextMuted
	}
}

// abandonedAfter is how long an unfinished conversation stays worth a mark in
// the list.
const abandonedAfter = 24 * time.Hour

// abandoned says a conversation stopped too long ago to still want the user's
// eye. A collected session's file says "open" until its CLI writes a closing
// word; a terminal closed days ago leaves that word unwritten, so the row
// would otherwise wear an attention dot forever. A conversation waiting for an
// answer is never abandoned — that one is the user's turn, however old.
func abandoned(status, reason string, updated, now time.Time) bool {
	return status == "incomplete" && reason != "input_required" &&
		updated.Before(now.Add(-abandonedAfter))
}

// quietStatus is a session that ended, or stopped so long ago it is history:
// the list draws no mark for it, and its word shows only in the tooltip and
// the detail header.
func quietStatus(status, reason string, updated, now time.Time) bool {
	switch status {
	case "completed", "done", "idle", "cancelled", "stopped", "archived":
		return true
	}
	return abandoned(status, reason, updated, now)
}

func statusLabel(status, reason string) string {
	if label := waitLabel(model.Session{Status: status, IncompleteReason: reason}); label != "" {
		return label
	}
	switch status {
	case "running", "in_progress", "working", "starting", "active":
		return "运行中"
	case "completed", "done", "idle":
		return "已完成"
	case "waiting":
		return "待回答"
	case "incomplete":
		switch reason {
		case "input_required":
			return "待回答"
		case "timeout":
			return "已超时"
		case "busy":
			return "未启动"
		case "interrupted":
			return "已中断"
		default:
			return "未完成"
		}
	case "held":
		return "收尾中"
	case "failed", "error":
		return "失败"
	case "cancelled", "stopped":
		return "已取消"
	case "archived":
		return "已归档"
	default:
		return status
	}
}

func toolKindLabel(kind string) string {
	switch kind {
	case model.ToolShell:
		return "SHELL"
	case model.ToolRead:
		return "READ"
	case model.ToolWrite:
		return "WRITE"
	case model.ToolEdit:
		return "EDIT"
	case model.ToolSearch:
		return "SEARCH"
	case model.ToolWeb:
		return "WEB"
	case model.ToolTask:
		return "TASK"
	default:
		return "TOOL"
	}
}

func toolKindColor(t *ui.Theme, kind string) ui.Color {
	switch kind {
	case model.ToolShell:
		return ui.RGB(122, 132, 148)
	case model.ToolRead:
		return ui.RGB(92, 132, 186)
	case model.ToolWrite:
		return ui.RGB(180, 140, 60)
	case model.ToolEdit:
		return ui.RGB(84, 154, 116)
	case model.ToolSearch:
		return ui.RGB(150, 112, 180)
	case model.ToolWeb:
		return ui.RGB(80, 150, 160)
	case model.ToolTask:
		return ui.RGB(180, 110, 110)
	default:
		return t.TextMuted
	}
}

// clipRunes shortens a one-line label in the middle, keeping both ends.
// oneLine flattens a message for a compact row.
func oneLine(s string, max int) string {
	return clipRunes(strings.Join(strings.Fields(s), " "), max)
}

func clipRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	if max < 5 {
		return string(r[:max])
	}
	head := (max - 1) / 2
	tail := max - 1 - head
	return string(r[:head]) + "…" + string(r[len(r)-tail:])
}

// clipLines keeps the first n lines of a tool's output, with a count of what
// was left out, so a verbose command cannot make one turn fill the window.
func clipLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n], "\n") + fmt.Sprintf("\n… %d lines omitted", len(lines)-n)
}
