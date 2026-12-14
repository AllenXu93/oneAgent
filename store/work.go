package store

import (
	"context"
	"errors"
	"time"
)

var ErrWorkConflict = errors.New("conflicting work report")
var ErrWorkNotFound = errors.New("work report or item not found")

const (
	WorkReceived   = "received"
	WorkMatched    = "matched"
	WorkDuplicate  = "duplicate"
	WorkConflicted = "conflicted"
	WorkSuperseded = "superseded"
)

type WorkReport struct {
	Goal       string   `json:"goal"`
	Progress   string   `json:"progress"`
	Next       string   `json:"next,omitempty"`
	Outputs    []string `json:"outputs,omitempty"`
	References []string `json:"references,omitempty"`
}

type WorkRequest struct {
	RequestID string     `json:"request_id"`
	Engine    string     `json:"engine,omitempty"`
	NativeID  string     `json:"native_id,omitempty"`
	ManagedID string     `json:"managed_id,omitempty"`
	CWD       string     `json:"cwd,omitempty"`
	Report    WorkReport `json:"report"`
}

type WorkReceipt struct {
	State   string `json:"state"`
	Receipt string `json:"receipt"`
}

type WorkReceiptCount struct {
	Engine     string `json:"engine"`
	State      string `json:"state"`
	Supplement bool   `json:"supplement"`
	Count      int    `json:"count"`
}

type WorkSource struct {
	ID             string    `json:"id"`
	Origin         string    `json:"origin"`
	SourceID       string    `json:"source_id,omitempty"`
	ConversationID string    `json:"conversation_id,omitempty"`
	TurnID         string    `json:"turn_id,omitempty"`
	Goal           string    `json:"goal"`
	Progress       string    `json:"progress"`
	Next           string    `json:"next,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type WorkItem struct {
	LocalOutputs    []string     `json:"local_outputs,omitempty"`
	Primary         string       `json:"primary,omitempty"`
	OriginalOutputs []string     `json:"original_outputs,omitempty"`
	Sources         []WorkSource `json:"sources,omitempty"`
	Origin          string       `json:"origin,omitempty"`
	ID              string       `json:"id"`
	Goal            string       `json:"goal"`
	Progress        string       `json:"progress"`
	Next            string       `json:"next,omitempty"`
	Outputs         []string     `json:"outputs,omitempty"`
	References      []string     `json:"references,omitempty"`
	UpdatedAt       time.Time    `json:"updated_at"`
}

type WorkFileRequest struct {
	CWD    string     `json:"cwd"`
	Report WorkReport `json:"report"`
}

type WorkMatch struct {
	Receipt        string    `json:"receipt"`
	Engine         string    `json:"engine"`
	NativeID       string    `json:"native_id"`
	ManagedID      string    `json:"managed_id,omitempty"`
	SourceID       string    `json:"source_id,omitempty"`
	ConversationID string    `json:"conversation_id"`
	TurnID         string    `json:"turn_id"`
	CallID         string    `json:"call_id"`
	ObservedAt     time.Time `json:"observed_at,omitempty"`
}

type WorkPending struct {
	WorkRequest
	WorkReceipt
	CreatedAt    time.Time         `json:"created_at"`
	LocalOutputs map[string]string `json:"-"`
}

// WorkRecord stores the admitted payload and its eventual canonical match.
type WorkRecord struct {
	WorkPending
	Match         WorkMatch
	RequestDigest string
	ReportDigest  string
	Locators      []string
	ItemID        string
	Supplement    bool
}

// WorkTx is the storage used for atomic receipt admission and turn attribution.
type WorkTx interface {
	ByRequest(ctx context.Context, requestID string) (WorkRecord, error)
	ByReceipt(ctx context.Context, receipt string) (WorkRecord, error)
	Insert(ctx context.Context, record WorkRecord) error
	Update(ctx context.Context, record WorkRecord) error
	TurnReports(ctx context.Context, match WorkMatch) ([]WorkRecord, error)
	GoalReports(ctx context.Context, match WorkMatch, goal string) ([]WorkRecord, error)
	LinkedGoalReports(ctx context.Context, source, goal string) ([]WorkRecord, error)
	WorkAttachments(ctx context.Context) ([]WorkAttachment, error)
	ItemID(ctx context.Context, match WorkMatch, goal, scope string) (string, error)
	InsertItem(ctx context.Context, match WorkMatch, goal, scope, id string) error
	DeleteReceipt(ctx context.Context, receipt, state string) error
	DeleteBefore(ctx context.Context, state string, cutoff time.Time) error
}

type WorkRepository interface {
	PutWorkFile(ctx context.Context, item WorkItem) error
	EnsureWorkFile(ctx context.Context, item WorkItem) (WorkItem, error)
	WorkFiles(ctx context.Context) ([]WorkItem, error)
	WorkAttachments(ctx context.Context) ([]WorkAttachment, error)
	PutWorkAttachment(ctx context.Context, attachment WorkAttachment) error
	SourceID() string
	Transact(ctx context.Context, apply func(WorkTx) error) error
	PendingWork(ctx context.Context, since time.Time) ([]WorkPending, error)
	LinkedWork(ctx context.Context) ([]WorkRecord, error)
}

type WorkAttachment struct {
	ItemID string
	Path   string
	Kind   string
}

type WorkPrepareRequest struct {
	Selector string `json:"selector"`
	Root     string `json:"root,omitempty"`
}

type WorkPrepared struct {
	ID        string `json:"id"`
	Directory string `json:"directory"`
	Primary   string `json:"primary"`
}

type WorkAttachRequest struct {
	Selector string `json:"selector"`
	Path     string `json:"path"`
	Kind     string `json:"kind"`
}
