package store

import (
	"cmp"
	"context"
	"slices"

	"github.com/AllenXu93/oneAgent/engine"
)

// TranscriptRecord keeps a transport cursor separate from its event's place
// in the conversation.
type TranscriptRecord struct {
	Cursor, Offset int64
	Index          int
	Event          engine.Event
}

// IndexTranscriptRecords prepares the transcript used by the directory and
// in-memory stores. Postgres materializes the same index in its events table.
// Drivers declaring NativeFileOrder keep byte-offset order authoritative even
// when step-start timestamps skew across parallel or background tools.
func IndexTranscriptRecords(ref Ref, records []TranscriptRecord) {
	fileOrder := engine.CapabilitiesOf(ref.Engine).NativeFileOrder
	slices.SortFunc(records, func(a, b TranscriptRecord) int {
		if fileOrder {
			return cmp.Or(cmp.Compare(a.Offset, b.Offset), cmp.Compare(a.Index, b.Index), a.Event.Time.Compare(b.Event.Time))
		}
		return cmp.Or(a.Event.Time.Compare(b.Event.Time), cmp.Compare(a.Offset, b.Offset), cmp.Compare(a.Index, b.Index))
	})
	events := make([]engine.Event, len(records))
	for i := range records {
		records[i].Event.MessageID = NativeMessageIdentity(ref, records[i].Offset, records[i].Index)
		events[i] = records[i].Event
	}
	for i, e := range engine.IndexTranscript(events, nil) {
		// Keep raw message content and tool fields intact.
		records[i].Event.TurnID = e.TurnID
		records[i].Event.Position = e.Position
		records[i].Event.TurnOrder = e.TurnOrder
		records[i].Event.TurnStarted = e.TurnStarted
	}
}

func TranscriptRecordsAfter(records []TranscriptRecord, after int64, tail int) ([]engine.Event, int64) {
	next := after
	out := make([]engine.Event, 0, len(records))
	for _, record := range records {
		if record.Cursor > after {
			out = append(out, record.Event)
			next = max(next, record.Cursor)
		}
	}
	if tail > 0 && len(out) > tail {
		out = out[len(out)-tail:]
	}
	return out, next
}

func TranscriptRecordWindow(records []TranscriptRecord, before int64, tail int) (Transcript, error) {
	end := len(records)
	if before > 0 {
		end = slices.IndexFunc(records, func(r TranscriptRecord) bool { return r.Cursor == before })
		if end < 0 {
			return Transcript{}, ErrHistoryCursor
		}
	}
	start := max(0, end-tail)
	page := Transcript{Events: make([]engine.Event, 0, end-start), HasEarlier: start > 0}
	if page.HasEarlier && start < end {
		page.Previous = records[start].Cursor
	}
	for _, record := range records[start:end] {
		page.Events = append(page.Events, record.Event)
		page.Next = max(page.Next, record.Cursor)
	}
	if before == 0 {
		for _, record := range records[:start] {
			page.Next = max(page.Next, record.Cursor)
		}
	}
	return page, nil
}

// TurnWindowReader pages by indexed turn, including late events of those
// turns. Before is an exclusive event cursor identifying the boundary turn.
type TurnWindowReader interface {
	ReadTurnWindow(ctx context.Context, ref Ref, before int64, tail int) (Transcript, error)
}

func TranscriptTurnWindow(records []TranscriptRecord, before int64, tail int) (Transcript, error) {
	var page Transcript
	last := 0
	for _, r := range records {
		if before == 0 {
			last = max(last, r.Event.TurnOrder)
			page.Next = max(page.Next, r.Cursor)
		} else if r.Cursor == before {
			last = r.Event.TurnOrder - 1
			break
		}
	}
	if before != 0 && last <= 0 {
		return Transcript{}, ErrHistoryCursor
	}
	first := max(1, last-tail+1)
	for _, r := range records {
		if order := r.Event.TurnOrder; order >= first && order <= last {
			if page.TurnCursors == nil {
				page.TurnCursors = make(map[int]int64)
			}
			if _, ok := page.TurnCursors[order]; !ok {
				page.TurnCursors[order] = r.Cursor
			}
			if first > 1 && len(page.Events) == 0 {
				page.Previous, page.HasEarlier = r.Cursor, true
			}
			page.Events = append(page.Events, r.Event)
			page.Next = max(page.Next, r.Cursor)
		}
	}
	return page, nil
}
