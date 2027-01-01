package turnview

import (
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestSummarizeFoldsATurnWithoutItsBlocks(t *testing.T) {
	at := time.Now().UTC()
	events := []engine.Event{
		{Type: engine.TypeUser, Text: "fix the build", Time: at, TurnID: "t1"},
		{Type: engine.TypeThinking, StreamID: "th", Text: "look", Time: at.Add(time.Second), TurnID: "t1"},
		{Type: engine.TypeToolUse, CallID: "c1", Tool: "shell", Summary: "go build", Time: at.Add(2 * time.Second), TurnID: "t1"},
		{Type: engine.TypeToolResult, CallID: "c1", Output: "ok", Time: at.Add(3 * time.Second), TurnID: "t1"},
		{Type: engine.TypeAssistant, StreamID: "a", Text: "it builds now", NativeMessageID: "native-final", Time: at.Add(4 * time.Second), TurnID: "t1"},
		{Type: engine.TypeNotice, Kind: engine.NoticeCompact, Text: "compacted", Time: at.Add(5 * time.Second), TurnID: "t1"},
		{Type: engine.TypeUser, Text: "thanks", Time: at.Add(6 * time.Second), TurnID: "t2"},
	}
	turns := Build(events, "", "")
	views := Summarize(turns)
	if len(views) != 2 {
		t.Fatalf("summaries = %+v, want two turns", views)
	}
	first := views[0]
	if first.Key != "id:t1" || first.User != "fix the build" || first.Reply != "it builds now" {
		t.Fatalf("first summary = %+v", first)
	}
	if got := SummaryTurn(first).Blocks[1].NativeID; got != "native-final" {
		t.Fatalf("folded reply lost its fork point: %q", got)
	}
	if first.Tools != 1 || first.Thinking != 1 {
		t.Fatalf("counts = tools %d thinking %d", first.Tools, first.Thinking)
	}
	if len(first.Notices) != 1 || first.Notices[0] != "compact: compacted" {
		t.Fatalf("notices = %v", first.Notices)
	}
	// The second turn has no reply yet, so it is still running.
	if views[1].Status != "running" || views[1].Reply != "" {
		t.Fatalf("second summary = %+v", views[1])
	}
}

func TestSummaryPreservesStandaloneImagesAndReplyAttachments(t *testing.T) {
	generated := engine.MessagePart{Type: "image", AttachmentID: "generation", Status: "ready"}
	screenshot := engine.MessagePart{Type: "image", AttachmentID: "screenshot", Status: "ready"}
	reply := strings.Repeat("字", 240)
	turn := &Turn{Blocks: []*Block{
		{Kind: BlockAssistant, Parts: []engine.MessagePart{generated}},
		{Kind: BlockAssistant, Text: reply, Parts: []engine.MessagePart{{Type: "text", Text: reply}, screenshot}},
	}}
	folded := SummaryTurn(View(turn))
	if len(folded.Blocks) != 2 || len(folded.Blocks[0].Parts) != 1 || folded.Blocks[0].Parts[0] != generated {
		t.Fatalf("folded generation = %+v", folded.Blocks)
	}
	parts := folded.Blocks[1].Parts
	if len(parts) != 2 || parts[1] != screenshot || len([]rune(parts[0].Text)) != 201 {
		t.Fatalf("folded reply parts = %+v", parts)
	}
}

// TestSummaryTurnBuildsARowWithoutTheWork: a row built from a summary shows
// the prompt, the reply preview and the notices, and says how much work it
// folds without carrying any of it.
func TestSummaryTurnBuildsARowWithoutTheWork(t *testing.T) {
	at := time.Now().UTC()
	row := TurnView{
		Key: "id:t1", ID: "t1", Index: 2, Status: "done",
		User: "fix the build", Reply: "it builds now", Notices: []string{"compact: compacted"},
		Tools: 3, Thinking: 2, Started: at, Finished: at.Add(time.Minute),
		Cost: CostSummary{CostUSD: 0.5},
	}
	turn := SummaryTurn(row)
	if !turn.Summary || turn.ToolCount != 3 || turn.ThinkingCount != 2 {
		t.Fatalf("summary row = %+v", turn)
	}
	if turn.Key != "id:t1" || turn.Index != 2 || turn.Cost.CostUSD != 0.5 {
		t.Fatalf("identity or price lost: %+v", turn)
	}
	var kinds []string
	for _, b := range turn.Blocks {
		kinds = append(kinds, b.Kind)
	}
	if got := strings.Join(kinds, ","); got != "user,assistant,notice" {
		t.Fatalf("blocks = %s, want the row's preview only", got)
	}
}

func TestSummarizeNamesTheLiveTurn(t *testing.T) {
	at := time.Now().UTC()
	turns := Build([]engine.Event{
		{Type: engine.TypeUser, Text: "one", Time: at, TurnID: "t1"},
		{Type: engine.TypeAssistant, Text: "done", Time: at.Add(time.Second), TurnID: "t1"},
		{Type: engine.TypeUser, Text: "two", Time: at.Add(2 * time.Second), TurnID: "t2"},
	}, "", "")
	view := SessionOf("session", "in_progress", "", turns)
	if view.LiveTurnID != "t2" {
		t.Fatalf("live turn = %q, summaries = %+v", view.LiveTurnID, view.Turns)
	}
	// A caller that knows the live turn keeps it even before the turn's first
	// event has been read.
	view = SessionOf("session", "in_progress", "t9", turns)
	if view.LiveTurnID != "t9" {
		t.Fatalf("live turn = %q", view.LiveTurnID)
	}
}

func TestCountTurnsCountsGroupsNotEvents(t *testing.T) {
	at := time.Now().UTC()
	events := []engine.Event{
		{Type: engine.TypeUser, Text: "a", Time: at, TurnID: "t1"},
		{Type: engine.TypeAssistant, Text: "b", Time: at.Add(time.Second), TurnID: "t1"},
		{Type: engine.TypeUser, Text: "c", Time: at.Add(2 * time.Second), TurnID: "t2"},
		{Type: engine.TypeAssistant, Text: "d", Time: at.Add(3 * time.Second), TurnID: "t2"},
		{Type: engine.TypeAssistant, Text: "e", Time: at.Add(4 * time.Second), TurnID: "t2"},
	}
	if got := CountTurns(events); got != 2 {
		t.Fatalf("CountTurns = %d, want 2", got)
	}
	if got := CountTurns(nil); got != 0 {
		t.Fatalf("CountTurns(nil) = %d", got)
	}
}

func TestPreviewKeepsTheStartOfALongReply(t *testing.T) {
	long := strings.Repeat("字", 240)
	got := preview("  " + long + "  ")
	if !strings.HasPrefix(got, "字") || !strings.HasSuffix(got, "…") {
		t.Fatalf("preview = %q", got)
	}
	if n := len([]rune(got)); n != 201 {
		t.Fatalf("preview holds %d runes, want 201", n)
	}
}

func TestSummaryPreservesImageOnlyPrompt(t *testing.T) {
	image := engine.MessagePart{Type: "image", AttachmentID: "photo"}
	row := View(&Turn{Blocks: []*Block{{Kind: BlockUser, Parts: []engine.MessagePart{image}}}})
	prompt := SummaryTurn(row).Blocks
	if len(prompt) != 1 || len(prompt[0].Parts) != 1 || prompt[0].Parts[0] != image {
		t.Fatalf("prompt lost: %+v", prompt)
	}
}

func TestSummaryKeepsSteersAroundLatestReply(t *testing.T) {
	events := engine.Canonicalize([]engine.Event{
		{Type: engine.TypeUser, Text: "start"},
		{Type: engine.TypeToolUse, Tool: "shell"},
		{Type: engine.TypeUser, Kind: engine.UserSteer, Text: "first", MessageID: "before"},
		{Type: engine.TypeToolResult, Output: "ok"},
		{Type: engine.TypeAssistant, Text: "working"},
		{Type: engine.TypeUser, Kind: engine.UserSteer, Text: "second", MessageID: "after"},
		{Type: engine.TypeUser, Text: "next"},
	})
	if events[1].CallID == "" || events[3].CallID != events[1].CallID || events[5].TurnID != events[0].TurnID || events[6].TurnID == events[5].TurnID {
		t.Fatalf("steer split the turn: %+v", events)
	}
	rows := Summarize(Build(events, "", ""))
	if len(rows) != 2 || len(rows[0].Steers) != 2 {
		t.Fatal(rows)
	}
	blocks := SummaryTurn(rows[0]).Blocks
	if len(blocks) != 4 || blocks[0].Text != "start" || blocks[1].MessageID != "before" || blocks[2].Text != "working" || blocks[3].MessageID != "after" {
		t.Fatalf("missing or displaced prompt: %+v", blocks)
	}
}

func TestSummaryPageCompleteRepliesWithinBudget(t *testing.T) {
	reply := strings.Repeat("段落\n", 120)
	parts := []engine.MessagePart{{Type: "text", Text: reply}, {Type: "image", AttachmentID: "image"}}
	turns := []*Turn{
		{ID: "first", Blocks: []*Block{{Kind: BlockAssistant, Text: reply}}},
		{ID: "second", Blocks: []*Block{{Kind: BlockTool}, {Kind: BlockAssistant, Text: reply, Parts: parts}}},
		{ID: "third", Blocks: []*Block{{Kind: BlockAssistant, Text: reply}}},
		{ID: "waiting", Blocks: []*Block{{Kind: BlockUser, Text: "下一轮"}}},
	}
	page := SummarizePage(turns, true, len(reply)*2)
	if !page[0].ReplyTruncated || page[1].ReplyTruncated || page[1].Reply != reply || page[1].Tools != 1 ||
		len(page[1].ReplyParts) != 2 || page[1].ReplyParts[0].Text != reply || page[1].ReplyParts[1] != parts[1] ||
		page[2].Reply != reply || page[2].ReplyTruncated {
		t.Fatal("expected two complete replies with ordered parts")
	}
	older := SummarizePage(turns, false, len(reply)*2)
	if older[0].Reply != reply || !older[1].ReplyTruncated || older[2].Reply != reply || parts[0].Text != reply {
		t.Fatal("an oversized reply should not starve smaller replies or mutate the turn")
	}
}

func TestWatchSummaryRoundTrip(t *testing.T) {
	raw := "[oneAgent session notification]\nsession: target\nturn: t1\nstatus: failed\nerror: first\nstatus: second"
	display := engine.DisplayPrompt("codex", raw, nil)
	if display == nil || display.Watch == nil || display.Watch.Error != "first\nstatus: second" {
		t.Fatal(display)
	}
	blocks := []*Block{{Kind: BlockWatch, Watch: display.Watch}, {Kind: BlockUser, Text: "follow up"}, {Kind: BlockAssistant, Text: "answer"}, {Kind: BlockWatch, Watch: &Watch{Session: "other", Status: "completed"}}}
	row := View(&Turn{Blocks: blocks})
	got := SummaryTurn(row).Blocks
	if len(got) != 4 || got[0].Kind != BlockWatch || *got[0].Watch != *display.Watch || got[1].Text != "follow up" || got[2].Text != "answer" || got[3].Watch.Session != "other" || len(row.Notices) != 0 {
		t.Fatalf("%+v", row)
	}
}
