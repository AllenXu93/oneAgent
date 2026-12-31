package workitem

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

func (s *Service) apply(ctx context.Context, tx store.WorkTx, record store.WorkRecord, match store.WorkMatch) error {
	if match.SourceID == "" {
		match.SourceID = s.db.SourceID()
	}
	nativeMatches := record.NativeID == "" || record.NativeID == match.NativeID
	if record.Engine == "gemini" {
		nativeMatches = !record.Supplement && record.ManagedID == "" && match.ManagedID == "" &&
			engine.IsGeminiWorkProject(record.NativeID) && engine.IsGeminiWorkSession(match.NativeID) &&
			match.ConversationID == "gemini:"+match.NativeID
	}
	if (record.Engine != "" && record.Engine != match.Engine) || !nativeMatches ||
		(record.ManagedID != "" && record.ManagedID != match.ManagedID) ||
		(record.NativeID == "" && record.ManagedID == "") {
		return store.ErrWorkConflict
	}
	if record.State != store.WorkReceived {
		if sameMatch(record.Match, match) {
			return nil
		}
		return store.ErrWorkConflict
	}
	if !record.Supplement && record.CreatedAt.Before(time.Now().UTC().Add(-pendingTTL)) {
		return store.ErrWorkNotFound
	}
	if match.ObservedAt.IsZero() {
		match.ObservedAt = record.CreatedAt
	}
	record.Match = match
	turn, err := tx.TurnReports(ctx, match)
	if err != nil {
		return err
	}
	for _, other := range turn {
		if other.Match.CallID == match.CallID && other.Supplement == record.Supplement {
			return store.ErrWorkConflict
		}
	}
	for _, other := range turn {
		if record.Supplement && !other.Supplement {
			record.State = store.WorkSuperseded
			return tx.Update(ctx, record)
		}
		if !record.Supplement && other.Supplement && other.State != store.WorkSuperseded {
			other.State, other.ItemID = store.WorkSuperseded, ""
			if err := tx.Update(ctx, other); err != nil {
				return err
			}
		}
	}
	for _, other := range turn {
		if other.Supplement != record.Supplement {
			continue
		}
		if other.State == store.WorkConflicted || other.Report.Goal != record.Report.Goal {
			return quarantineTurn(ctx, tx, turn, record)
		}
		if other.ReportDigest == record.ReportDigest {
			record.State = store.WorkDuplicate
			return tx.Update(ctx, record)
		}
	}
	record.State = store.WorkMatched
	if err := tx.Update(ctx, record); err != nil {
		return err
	}
	return linkGoal(ctx, tx, record)
}

func sameMatch(previous, next store.WorkMatch) bool {
	return previous.SourceID == next.SourceID && previous.Engine == next.Engine && previous.NativeID == next.NativeID &&
		previous.ConversationID == next.ConversationID && previous.TurnID == next.TurnID && previous.CallID == next.CallID
}

func quarantineTurn(ctx context.Context, tx store.WorkTx, turn []store.WorkRecord, record store.WorkRecord) error {
	for _, other := range append(turn, record) {
		if other.Supplement != record.Supplement || other.State == store.WorkConflicted {
			continue
		}
		other.State, other.ItemID = store.WorkConflicted, ""
		if err := tx.Update(ctx, other); err != nil {
			return err
		}
	}
	return nil
}

func linkGoal(ctx context.Context, tx store.WorkTx, record store.WorkRecord) error {
	match, goal := record.Match, record.Report.Goal
	reports, err := tx.GoalReports(ctx, match, goal)
	if err != nil {
		return err
	}
	reports, id, ambiguous := compatibleReports(record, reports)
	if ambiguous || !enoughEvidence(reports) {
		return nil
	}
	if id == "" {
		scope := strings.Join(record.Locators, " ")
		id, err = tx.ItemID(ctx, match, goal, scope)
		if errors.Is(err, store.ErrWorkNotFound) {
			id, err = existingItem(ctx, tx, reports)
			if err != nil {
				return err
			}
			if id == "" {
				id = newItemID()
			}
			err = tx.InsertItem(ctx, match, goal, scope, id)
		}
		if err != nil {
			return err
		}
	}
	for _, related := range reports {
		if related.ItemID != id {
			related.ItemID = id
			if err := tx.Update(ctx, related); err != nil {
				return err
			}
		}
	}
	return nil
}

// A complete locator defines a more specific scope within a conversation. Reports
// without locators can follow a unique local item while the scope is unambiguous.
func compatibleReports(current store.WorkRecord, reports []store.WorkRecord) ([]store.WorkRecord, string, bool) {
	incompatible := make(map[string]bool)
	hasOtherScope := false
	for _, report := range reports {
		if disjointLocators(current, report) {
			hasOtherScope = true
			if report.ItemID != "" {
				incompatible[report.ItemID] = true
			}
		}
	}
	var id string
	var related []store.WorkRecord
	for _, report := range reports {
		if report.Receipt != current.Receipt && (incompatible[report.ItemID] || disjointLocators(current, report) ||
			(hasOtherScope && report.ItemID == "" && len(report.Locators) == 0)) {
			continue
		}
		if id != "" && report.ItemID != "" && id != report.ItemID {
			return nil, "", true
		}
		if report.ItemID != "" {
			id = report.ItemID
		}
		related = append(related, report)
	}
	return related, id, false
}

func disjointLocators(a, b store.WorkRecord) bool {
	return len(a.Locators) != 0 && len(b.Locators) != 0 &&
		!slices.ContainsFunc(a.Locators, func(locator string) bool { return slices.Contains(b.Locators, locator) })
}

func enoughEvidence(reports []store.WorkRecord) bool {
	multipleTurns, multipleDigests := false, false
	for _, report := range reports {
		if len(report.Report.Outputs) != 0 {
			return true
		}
		multipleTurns = multipleTurns || report.Match.TurnID != reports[0].Match.TurnID
		multipleDigests = multipleDigests || report.ReportDigest != reports[0].ReportDigest
	}
	return multipleTurns && multipleDigests
}

func newItemID() string {
	var id [16]byte
	_, _ = rand.Read(id[:]) // crypto/rand terminates the process on entropy failure.
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func (s *Service) List(ctx context.Context) ([]store.WorkItem, error) {
	reports, err := s.db.LinkedWork(ctx)
	if err != nil {
		return nil, err
	}
	byItem := make(map[string][]store.WorkRecord)
	for _, report := range reports {
		byItem[report.ItemID] = append(byItem[report.ItemID], report)
	}
	items, err := s.db.WorkFiles(ctx)
	if err != nil {
		return nil, err
	}
	attachments, err := s.db.WorkAttachments(ctx)
	if err != nil {
		return nil, err
	}
	referencesByID := workAttachmentReferences(attachments)
	var confirmed []store.WorkItem
	for id, history := range byItem {
		if !enoughEvidence(history) {
			continue
		}
		slices.SortFunc(history, compareReports)
		item := store.WorkItem{ID: id}
		for _, report := range history {
			item.Goal, item.Progress, item.Next = report.Report.Goal, report.Report.Progress, report.Report.Next
			item.UpdatedAt = report.Match.ObservedAt
			item.Sources = append(item.Sources, store.WorkSource{ID: id, Origin: "session", SourceID: report.Match.SourceID, ConversationID: report.Match.ConversationID,
				TurnID: report.Match.TurnID, Goal: item.Goal, Progress: item.Progress, Next: item.Next, UpdatedAt: item.UpdatedAt})
			for _, original := range report.Report.Outputs {
				path, located := reportOutput(report, original)
				if path != "" {
					item.Outputs = union(item.Outputs, []string{path})
				}
				if located && path != original {
					item.OriginalOutputs = union(item.OriginalOutputs, []string{original})
				}
				if located && report.Match.SourceID == s.db.SourceID() {
					item.LocalOutputs = union(item.LocalOutputs, []string{path})
				}
			}
			item.References = union(item.References, report.Report.References)
		}
		item.References = union(item.References, referencesByID[id])
		reconcileWorkPaths(&item)
		confirmed = append(confirmed, item)
	}
	items = mergeRegisteredFiles(items, confirmed)
	addWorkAttachments(items, attachments)
	slices.SortFunc(items, func(a, b store.WorkItem) int {
		if a.UpdatedAt.Equal(b.UpdatedAt) {
			return cmp.Compare(a.ID, b.ID)
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	return items, nil
}

func compareReports(a, b store.WorkRecord) int {
	if order := a.Match.ObservedAt.Compare(b.Match.ObservedAt); order != 0 {
		return order
	}
	if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
		return order
	}
	return cmp.Compare(a.Receipt, b.Receipt)
}

func union(dst, src []string) []string {
	for _, value := range src {
		if !slices.Contains(dst, value) {
			dst = append(dst, value)
		}
	}
	return dst
}

// Merge only a one-to-one match between a registered primary and checked session outputs.
func mergeRegisteredFiles(files, confirmed []store.WorkItem) []store.WorkItem {
	byPath := make(map[string][]int)
	for i, item := range confirmed {
		for _, path := range item.LocalOutputs {
			byPath[path] = append(byPath[path], i)
		}
	}
	counts := make(map[int]int)
	for i := range files {
		if len(files[i].Outputs) != 0 {
			files[i].Primary = files[i].Outputs[0]
			files[i].LocalOutputs = slices.Clone(files[i].Outputs)
			for _, sessionIndex := range byPath[files[i].Primary] {
				counts[sessionIndex]++
			}
		}
	}
	merged := make(map[int]bool)
	for i := range files {
		file := &files[i]
		candidates := byPath[file.Primary]
		if len(candidates) != 1 || counts[candidates[0]] != 1 {
			continue
		}
		sessionIndex := candidates[0]
		item := confirmed[sessionIndex]
		file.Sources = append(item.Sources, store.WorkSource{ID: file.ID, Origin: "file",
			Goal: file.Goal, Progress: file.Progress, Next: file.Next, UpdatedAt: file.UpdatedAt})
		file.OriginalOutputs = union(file.OriginalOutputs, item.OriginalOutputs)
		file.Outputs = union(file.Outputs, item.Outputs)
		file.LocalOutputs = union(file.LocalOutputs, item.LocalOutputs)
		file.References = union(file.References, item.References)
		// Registration mtime is the file's timestamp, not another session update.
		file.Progress, file.Next = item.Progress, item.Next
		if item.UpdatedAt.After(file.UpdatedAt) {
			file.UpdatedAt = item.UpdatedAt
		}
		merged[sessionIndex] = true
	}
	for i, item := range confirmed {
		if !merged[i] {
			files = append(files, item)
		}
	}
	return files
}
