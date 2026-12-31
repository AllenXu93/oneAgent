package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
)

var ErrTurnResultsUnavailable = errors.New("turn results API unavailable")
var ErrTransientResultGone = errors.New("command result is no longer pending")
var ErrRequestConflict = errors.New("request ID already used for another message")

// StaleGenerationError reports that a fenced write or delete carried a
// source_generation lower than the remote store's monotonic generation.
// When OwnerKnown is true, Owner reports the remote session's authoritative
// owner (empty when ownership has been released) at CurrentGeneration.
type StaleGenerationError struct {
	CurrentGeneration int64
	Owner             string
	OwnerKnown        bool
}

func (e *StaleGenerationError) Error() string {
	return fmt.Sprintf("stale source generation (remote is at %d)", e.CurrentGeneration)
}

// StaleSummaryRevisionError reports that a same-generation turn summary or
// turn image upload carried a summary_revision strictly lower than the remote
// store's monotonic summary revision for that turn.
type StaleSummaryRevisionError struct {
	CurrentRevision int64
}

func (e *StaleSummaryRevisionError) Error() string {
	return fmt.Sprintf("stale summary revision (remote is at %d)", e.CurrentRevision)
}

// TurnImage binds one displayed image to the session that produced it. An
// empty TurnID is valid for native records with no trustworthy turn identity.
type TurnImage struct {
	Ref              Ref              `json:"ref"`
	TurnID           string           `json:"turn_id,omitempty"`
	Asset            turnresult.Asset `json:"asset"`
	Data             []byte           `json:"data,omitempty"`
	SourceGeneration int64            `json:"source_generation,omitempty"`
	SourceCWD        string           `json:"source_cwd,omitempty"`
	SummaryRevision  int64            `json:"summary_revision,omitempty"`
}

type TurnResultSink interface {
	PutTurnImage(context.Context, TurnImage) error
	PutTurnSummary(ctx context.Context, ref Ref, turn string, result turnresult.Reply) error
}

// ImageRepairCapable is optionally implemented by sinks that report whether
// the remote server replaces legacy corrupt stored turn images on backfill.
type ImageRepairCapable interface {
	SupportsCorruptImageRepair() bool
}

// SummaryRevisionCapable is optionally implemented by sinks that report whether
// the last turn image or turn summary upload was confirmed by a gateway replica
// supporting monotonic summary_revision writes.
type SummaryRevisionCapable interface {
	SupportsSummaryRevision() bool
}

// FencedDeleteSink optionally supports generation-fenced session deletion so a
// delayed delete request from an older generation cannot wipe a newer one.
type FencedDeleteSink interface {
	DeleteSessionBefore(ctx context.Context, ref Ref, beforeGeneration int64) error
}

// OwnerTakeoverSink optionally records a generation-fenced ownership takeover
// without physically deleting gateway-side events or turn results, hiding them
// while owner is non-empty and preserving gateway-only history if ownership is
// released (including concurrently with an in-flight takeover request).
type OwnerTakeoverSink interface {
	TakeoverSessionBefore(ctx context.Context, ref Ref, beforeGeneration int64, owner string) error
}

// ErrOwnerTakeoverUnsupported reports that the remote gateway does not expose
// the non-destructive owner takeover endpoint yet (for example when a newer
// daemon talks to an older gateway). Callers must not fall back to physical
// deletion and must not block unrelated sessions from syncing.
var ErrOwnerTakeoverUnsupported = errors.New("owner takeover endpoint unavailable")

// FencedSummarySink optionally supports generation-fenced turn summary writes
// so a delayed summary upload from an older generation cannot overwrite or
// resurrect results after a session replacement.
type FencedSummarySink interface {
	PutTurnSummaryAt(ctx context.Context, ref Ref, turn string, result turnresult.Reply, sourceGeneration int64) error
}

// BatchRevisionSink optionally reports whether WriteBatch modified any
// existing event in place (plain-text replacement or image parts update) so
// live WebSocket subscribers receive a revision notification.
type BatchRevisionSink interface {
	WriteBatchWithRevision(ctx context.Context, row Session, events []Event) (revised bool, err error)
}

type TurnResultStore interface {
	TurnResultSink
	GetTurnImage(ctx context.Context, ref Ref, id string) (TurnImage, error)
	GetTurnSummary(ctx context.Context, ref Ref, turn string) (turnresult.Reply, error)
	ListTurnSummaries(ctx context.Context, ref Ref, turns []string) ([]turnresult.Update, error)
	PutImageUpload(ctx context.Context, machine, owner, id string, content turnresult.Content) error
	GetImageUpload(ctx context.Context, machine, owner, id string) (turnresult.Content, error)
}

// TurnSummaryAssetLookup optionally resolves a turn summary's authoritative
// asset metadata by attachment ID without knowing its turn ID (for example on
// attachment downloads when turn_images has no cached row).
type TurnSummaryAssetLookup interface {
	LookupTurnSummaryAsset(ctx context.Context, ref Ref, assetID string) (turnresult.Asset, bool, error)
}

// TurnImageForTurnStore optionally resolves a turn-specific cached image
// (from CWD staging or parked per-turn candidates) when active turn_images
// does not hold that turn's declared version of the attachment ID.
type TurnImageForTurnStore interface {
	GetTurnImageForTurn(ctx context.Context, ref Ref, turn, id string) (TurnImage, error)
}

// TurnImageRemovalChecker optionally reports whether an attachment has been
// definitively removed from turnID (a non-pending, non-truncated summary omits
// id, a prune tombstone exists for turnID, no newer in-flight image/candidate
// exists for turnID, and no synced event in turnID still references id).
type TurnImageRemovalChecker interface {
	IsTurnImageRemoved(ctx context.Context, ref Ref, turnID, id string) (bool, error)
}

type ImageUploadSource interface {
	GetImageUpload(ctx context.Context, machine, owner, id string) (turnresult.Content, error)
}

type MachineCommandFinisher interface {
	FinishForMachine(ctx context.Context, machine string, id int64, output, failure string) error
}

// TransientResultStore removes a read-only relay after its response has been delivered.
type TransientResultStore interface {
	ForgetTurnResult(ctx context.Context, id int64) error
}

// MergeEventParts merges incoming event parts with existing stored parts when
// an event at the same (offset, index) is updated. If an attachment ID is
// already "ready" on the gateway and hasReady confirms valid bytes still exist
// in gateway storage, a non-ready downgrade from a restored backup or re-upload
// does not discard the ready status.
func MergeEventParts(existing, incoming []engine.MessagePart, sameContent bool, hasReady func(attachmentID string) bool) []engine.MessagePart {
	return MergeEventPartsAtGen(existing, incoming, engine.Event{}, sameContent, true, hasReady)
}

func samePartsTextAndLayout(existing, incoming []engine.MessagePart) bool {
	if len(existing) != len(incoming) {
		return false
	}
	for i := range existing {
		if existing[i].Type != incoming[i].Type || existing[i].Text != incoming[i].Text {
			return false
		}
		if existing[i].Type == "image" && existing[i].AttachmentID != "" && incoming[i].AttachmentID != existing[i].AttachmentID {
			return false
		}
	}
	return true
}

// ValidEventImageParts reports whether parts match the image/text layout of ev.
func ValidEventImageParts(ev engine.Event, incoming []engine.MessagePart) bool {
	ev.Type = engine.NormalizeType(ev.Type)
	mediaText := ev.MediaText()
	if mediaText == "" {
		for _, p := range incoming {
			if p.Type != "image" || p.Text != "" {
				return false
			}
		}
		return true
	}
	expected, _ := engine.MessageParts(mediaText)
	if len(expected) == 0 || len(expected) != len(incoming) {
		return false
	}
	for i := range expected {
		if expected[i].Type != incoming[i].Type || expected[i].Text != incoming[i].Text {
			return false
		}
	}
	return true
}

// MergeEventPartsAtGen merges incoming event parts with existing stored parts.
// Within the same source generation (!higherGen), incoming parts may only
// backfill valid image-bearing parts when none were stored or update image
// statuses without altering stored text parts or part layout.
func MergeEventPartsAtGen(existing, incoming []engine.MessagePart, ev engine.Event, sameContent, higherGen bool, hasReady func(attachmentID string) bool) []engine.MessagePart {
	if len(incoming) == 0 {
		if sameContent && len(existing) > 0 {
			return existing
		}
		return nil
	}
	if sameContent && !higherGen {
		if len(existing) > 0 {
			if !samePartsTextAndLayout(existing, incoming) && !(!ValidEventImageParts(ev, existing) && ValidEventImageParts(ev, incoming)) {
				return existing
			}
		} else if !ValidEventImageParts(ev, incoming) {
			return nil
		}
	}
	if !sameContent || len(existing) == 0 || hasReady == nil {
		return incoming
	}
	readyByID := map[string]engine.MessagePart{}
	for _, p := range existing {
		if p.Type == "image" && p.AttachmentID != "" && p.Status == "ready" {
			readyByID[p.AttachmentID] = p
		}
	}
	if len(readyByID) == 0 {
		return incoming
	}
	var out []engine.MessagePart
	for i, p := range incoming {
		if p.Type == "image" && p.AttachmentID != "" && p.Status != "ready" {
			if prev, ok := readyByID[p.AttachmentID]; ok && hasReady(p.AttachmentID) {
				if out == nil {
					out = make([]engine.MessagePart, len(incoming))
					copy(out, incoming)
				}
				out[i].Status = prev.Status
			}
		}
	}
	if out != nil {
		return out
	}
	return incoming
}

// MergeSummaryImages preserves already-ready image metadata in an existing
// turn summary at the same generation when an incoming summary downgrades an
// attachment to non-ready while gateway still holds valid ready bytes.
func MergeSummaryImages(existing, incoming turnresult.Reply, hasReady func(attachmentID string) bool) turnresult.Reply {
	if len(existing.Images) == 0 || len(incoming.Images) == 0 || hasReady == nil {
		return incoming
	}
	readyByID := map[string]turnresult.Asset{}
	for _, a := range existing.Images {
		if a.ID != "" && a.Status == "ready" {
			readyByID[a.ID] = a
		}
	}
	if len(readyByID) == 0 {
		return incoming
	}
	var imgs []turnresult.Asset
	for i, a := range incoming.Images {
		if a.ID != "" && a.Status != "ready" {
			if prev, ok := readyByID[a.ID]; ok && hasReady(a.ID) {
				if imgs == nil {
					imgs = make([]turnresult.Asset, len(incoming.Images))
					copy(imgs, incoming.Images)
				}
				imgs[i] = prev
			}
		}
	}
	if imgs != nil {
		incoming.Images = imgs
	}
	return incoming
}

func canonicalJSONRaw(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if b, err := json.Marshal(json.RawMessage(trimmed)); err == nil {
		return b
	}
	return raw
}

func sameJSONRaw(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	return bytes.Equal(canonicalJSONRaw(a), canonicalJSONRaw(b))
}

// SameEventContent reports whether two stored events have identical content
// across all persisted fields other than Parts and synthesized MessageID.
// Timestamps are compared at microsecond precision to match PostgreSQL
// timestamptz storage, and valid JSON Input payloads are compared after
// compaction so SQLite JSON normalization does not break backfill matching.
func SameEventContent(a, b engine.Event) bool {
	if !a.Time.Truncate(time.Microsecond).Equal(b.Time.Truncate(time.Microsecond)) {
		return false
	}
	if a.Turn != b.Turn ||
		a.TurnID != b.TurnID ||
		a.Seq != b.Seq ||
		a.Type != b.Type ||
		a.Text != b.Text ||
		a.Tool != b.Tool ||
		a.CallID != b.CallID ||
		a.Kind != b.Kind ||
		a.Command != b.Command ||
		a.Path != b.Path ||
		a.Pattern != b.Pattern ||
		a.OldText != b.OldText ||
		a.NewText != b.NewText ||
		a.StreamID != b.StreamID ||
		a.DeltaSnapshot != b.DeltaSnapshot ||
		a.Imported != b.Imported ||
		!sameJSONRaw(a.Input, b.Input) ||
		a.Output != b.Output ||
		a.OutputBytes != b.OutputBytes ||
		a.IsError != b.IsError ||
		a.Summary != b.Summary ||
		a.UsageID != b.UsageID ||
		a.NativeMessageID != b.NativeMessageID {
		return false
	}
	var ua, ub engine.TokenUsage
	if a.Usage != nil {
		ua = *a.Usage
	}
	if b.Usage != nil {
		ub = *b.Usage
	}
	return ua == ub
}

// PreservableImageAttachmentIDs returns the set of attachment IDs whose image
// reference is unchanged between existing and incoming at the same event
// position, so a higher-generation revision (such as updating TurnID or editing
// a sibling image URL) can preserve gateway-only ready bytes for unchanged
// images while still downgrading modified or removed images.
func PreservableImageAttachmentIDs(existing, incoming engine.Event) map[string]bool {
	if !existing.Time.Truncate(time.Microsecond).Equal(incoming.Time.Truncate(time.Microsecond)) {
		return nil
	}
	existing.Type = engine.NormalizeType(existing.Type)
	incoming.Type = engine.NormalizeType(incoming.Type)
	if existing.Type != incoming.Type ||
		existing.Tool != incoming.Tool ||
		existing.CallID != incoming.CallID ||
		existing.NativeMessageID != incoming.NativeMessageID ||
		existing.IsError != incoming.IsError {
		return nil
	}
	if len(existing.Parts) == 0 {
		return nil
	}
	if existing.MediaText() == incoming.MediaText() {
		out := map[string]bool{}
		for _, p := range existing.Parts {
			if p.Type == "image" && p.AttachmentID != "" {
				out[p.AttachmentID] = true
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	_, oldImgs := engine.MessageParts(existing.MediaText())
	_, newImgs := engine.MessageParts(incoming.MediaText())
	if len(oldImgs) == 0 || len(newImgs) == 0 || len(incoming.Parts) == 0 {
		return nil
	}
	type imgRef struct {
		source string
		alt    string
	}
	oldByID := map[string]imgRef{}
	for _, img := range oldImgs {
		if img.Source == "" || img.Part < 0 || img.Part >= len(existing.Parts) {
			continue
		}
		p := existing.Parts[img.Part]
		if p.Type == "image" && p.AttachmentID != "" {
			oldByID[p.AttachmentID] = imgRef{source: img.Source, alt: img.Alt}
		}
	}
	if len(oldByID) == 0 {
		return nil
	}
	var out map[string]bool
	for _, img := range newImgs {
		if img.Source == "" || img.Part < 0 || img.Part >= len(incoming.Parts) {
			continue
		}
		p := incoming.Parts[img.Part]
		if p.Type == "image" && p.AttachmentID != "" {
			if prev, ok := oldByID[p.AttachmentID]; ok && prev.source == img.Source && prev.alt == img.Alt {
				if out == nil {
					out = map[string]bool{}
				}
				out[p.AttachmentID] = true
			}
		}
	}
	return out
}

// IsRelativeImageSource reports whether source is a local relative file path
// (or relative file:// URL without a host) whose resolution depends on CWD.
func IsRelativeImageSource(source string) bool {
	u, err := url.Parse(source)
	if err != nil || source == "" || (u.Scheme != "" && (u.Scheme != "file" || u.Host != "")) || u.Host != "" {
		return false
	}
	return !filepath.IsAbs(u.Path)
}

// DowngradeRelativeImageParts forces any relative-path image slot in parts
// whose AttachmentID is in downgraded to Status "missing", leaving absolute-
// path slots untouched.
func DowngradeRelativeImageParts(e engine.Event, parts []engine.MessagePart, downgraded map[string]bool) []engine.MessagePart {
	if len(parts) == 0 || len(downgraded) == 0 {
		return parts
	}
	e.Type = engine.NormalizeType(e.Type)
	_, imgs := engine.MessageParts(e.MediaText())
	if len(imgs) == 0 {
		return parts
	}
	var out []engine.MessagePart
	for _, img := range imgs {
		if !IsRelativeImageSource(img.Source) {
			continue
		}
		if img.Part >= 0 && img.Part < len(parts) {
			p := parts[img.Part]
			if p.Type == "image" && downgraded[p.AttachmentID] && p.Status != "missing" {
				if out == nil {
					out = append([]engine.MessagePart(nil), parts...)
				}
				out[img.Part].Status = "missing"
			}
		}
	}
	if out != nil {
		return out
	}
	return parts
}

// ReadyRelativeImageAttachmentIDs returns the attachment IDs whose relative-path
// image slots in e are explicitly marked "ready" (ignoring absolute-path slots
// even if they reuse the same attachment ID).
func ReadyRelativeImageAttachmentIDs(e engine.Event) map[string]bool {
	return relativeImageAttachmentIDs(e, true)
}

// RelativeImageAttachmentIDs returns the attachment IDs in e.Parts that
// correspond to relative image references in e.MediaText().
func RelativeImageAttachmentIDs(e engine.Event) map[string]bool {
	return relativeImageAttachmentIDs(e, false)
}

func relativeImageAttachmentIDs(e engine.Event, readyOnly bool) map[string]bool {
	e.Type = engine.NormalizeType(e.Type)
	_, imgs := engine.MessageParts(e.MediaText())
	if len(imgs) == 0 || len(e.Parts) == 0 {
		return nil
	}
	var out map[string]bool
	for _, img := range imgs {
		if !IsRelativeImageSource(img.Source) {
			continue
		}
		if img.Part < 0 || img.Part >= len(e.Parts) {
			continue
		}
		p := e.Parts[img.Part]
		if p.AttachmentID != "" && (!readyOnly || p.Type == "image" && p.Status == "ready") {
			if out == nil {
				out = map[string]bool{}
			}
			out[p.AttachmentID] = true
		}
	}
	return out
}
