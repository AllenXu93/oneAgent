package handoff

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/AllenXu93/oneAgent/store"
)

type MessageRef struct {
	ID      string `json:"id"`
	Preview string `json:"preview"`
}
type Revision struct {
	Branch string `json:"branch,omitempty"`
	Head   string `json:"head"`
}
type Scope struct {
	UserMessages   []MessageRef `json:"user_messages,omitempty"`
	Base           string       `json:"base"`
	Paths          []string     `json:"paths"`
	KnownBaseline  bool         `json:"known_baseline"`
	Requirement    string       `json:"requirement,omitempty"`
	SourceRevision *Revision    `json:"source_revision,omitempty"`
	Subdir         string       `json:"subdir,omitempty"`
	Worktree       string       `json:"worktree,omitempty"`
	WorktreePath   string       `json:"worktree_path,omitempty"`
}
type Request struct {
	MessageRef      string    `json:"message_ref,omitempty"`
	OmitRequirement bool      `json:"omit_requirement,omitempty"`
	Machine         string    `json:"machine"`
	Engine          string    `json:"engine"`
	Model           string    `json:"model,omitempty"`
	Effort          string    `json:"effort,omitempty"`
	Instruction     string    `json:"instruction"`
	Base            string    `json:"base"`
	Paths           []string  `json:"paths"`
	SourceRevision  *Revision `json:"source_revision,omitempty"`
	SourceTurnID    string    `json:"source_turn_id,omitempty"`
	Worktree        string    `json:"worktree,omitempty"`
	UseWorkspace    bool      `json:"use_workspace,omitempty"`
}
type Record struct {
	ID          string    `json:"id"`
	Workspace   string    `json:"workspace"`
	Source      store.Ref `json:"source"`
	SourceDir   string    `json:"source_dir"`
	Requirement string    `json:"requirement,omitempty"`
	Request
	Tree            string `json:"tree"`
	Subdir          string `json:"subdir,omitempty"`
	SourceDirIndex  int    `json:"source_dir_index,omitempty"`
	SourceRemote    string `json:"source_remote,omitempty"`
	TargetWorkspace string `json:"target_workspace"`
	DispatchID      string `json:"dispatch_id,omitempty"`
}
type Child struct {
	ID       string `json:"id"`
	NativeID string `json:"native_id,omitempty"`
	CWD      string `json:"cwd"`
	Status   string `json:"status"`
}
type Task struct {
	CurrentWorkspace string `json:"current_workspace"`
	WorkspaceName    string `json:"workspace_name,omitempty"`
	Record
	Child *Child `json:"child,omitempty"`
}

// Documents holds immutable objects. Put is atomic and idempotent. Missing
// objects satisfy errors.Is(err, fs.ErrNotExist).
type Documents interface {
	PutHandoff(context.Context, string, string, []byte) error
	GetHandoff(context.Context, string, string) ([]byte, error)
	ListHandoffs(context.Context, string) ([]string, error)
}

func Digest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

var docID = regexp.MustCompile("^[a-f0-9]{64}$")

func ValidID(id string) bool { return docID.MatchString(id) }

func Publish(ctx context.Context, d Documents, r Record, s Snapshot) (Record, error) {
	r.ID = ""
	r.Base = s.Base
	r.Tree = s.Tree
	r.Subdir = s.Subdir
	r.Paths = s.Paths
	if r.UseWorkspace && r.DispatchID == "" {
		r.DispatchID = rand.Text()
	}
	data, err := json.Marshal(r)
	if err != nil {
		return r, err
	}
	r.ID = Digest(data)
	if !r.UseWorkspace {
		// Metadata becomes visible only after the immutable payload is durable.
		if err = d.PutHandoff(ctx, "patch", r.ID, s.Patch); err != nil {
			return r, err
		}
	}
	data, err = json.Marshal(r)
	if err == nil {
		err = d.PutHandoff(ctx, "record", r.ID, data)
	}
	return r, err
}
func Load(ctx context.Context, d Documents, id string) (Record, error) {
	var r Record
	if !ValidID(id) {
		return r, fs.ErrInvalid
	}
	data, e := d.GetHandoff(ctx, "record", id)
	if e != nil {
		return r, e
	}
	e = json.Unmarshal(data, &r)
	if e == nil {
		recorded := r.ID
		r.ID = ""
		body, err := json.Marshal(r)
		r.ID = recorded
		if err != nil || Digest(body) != id {
			return r, errors.New("handoff metadata checksum mismatch")
		}
	}
	if e == nil && r.ID != id {
		e = errors.New("inconsistent handoff ID")
	}
	return r, e
}

type Directory struct {
	root string
	mu   sync.Mutex
}

func OpenDirectory(root string) (*Directory, error) {
	if !filepath.IsAbs(root) {
		return nil, errors.New("handoff directory must be absolute")
	}
	for _, kind := range []string{"patch", "record", "child", store.WorkspaceRulesKind} {
		if e := os.MkdirAll(filepath.Join(root, kind), 0700); e != nil {
			return nil, e
		}
	}
	return &Directory{root: root}, nil
}
func (d *Directory) path(kind, id string) (string, error) {
	if (kind != "patch" && kind != "record" && kind != "child" && kind != store.WorkspaceRulesKind) || !ValidID(id) {
		return "", fs.ErrInvalid
	}
	ext := ".json"
	if kind == "patch" {
		ext = ".patch"
	}
	return filepath.Join(d.root, kind, id+ext), nil
}
func (d *Directory) GetHandoff(ctx context.Context, kind, id string) ([]byte, error) {
	p, e := d.path(kind, id)
	if e != nil {
		return nil, e
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	return os.ReadFile(p)
}
func (d *Directory) PutHandoff(ctx context.Context, kind, id string, data []byte) error {
	if kind == store.WorkspaceRulesKind {
		return fs.ErrInvalid
	}
	p, e := d.path(kind, id)
	if e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if old, e := os.ReadFile(p); e == nil {
		if bytes.Equal(old, data) {
			return nil
		}
		return errors.New("immutable handoff conflict")
	} else if !errors.Is(e, fs.ErrNotExist) {
		return e
	}
	return writeDocument(p, data)
}

func writeDocument(p string, data []byte) error {
	f, e := os.CreateTemp(filepath.Dir(p), ".upload-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(data); e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), p)
}
func (d *Directory) ListHandoffs(ctx context.Context, kind string) ([]string, error) {
	if kind != "record" {
		return nil, fs.ErrInvalid
	}
	files, e := os.ReadDir(filepath.Join(d.root, kind))
	if e != nil {
		return nil, e
	}
	ids := []string{}
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".json")
		if ok && ValidID(id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, ctx.Err()
}

func (r Record) Prompt() string {
	if r.Requirement == "" || r.Requirement == r.Instruction {
		return r.Instruction
	}
	return fmt.Sprintf("%s\n\n需求原文（引用）\n%s", r.Instruction, r.Requirement)
}

type Delivery struct {
	Record         Record   `json:"record"`
	Snapshot       Snapshot `json:"snapshot"`
	WorkspaceRules string   `json:"workspace_rules,omitempty"`
	TaskContext    string   `json:"task_context,omitempty"`
}

type CaptureResult struct {
	Message        string    `json:"message,omitempty"`
	Snapshot       Snapshot  `json:"snapshot"`
	Requirement    string    `json:"requirement,omitempty"`
	SourceRevision *Revision `json:"source_revision,omitempty"`
	SourceDirIndex int       `json:"source_dir_index,omitempty"`
	SourceRemote   string    `json:"source_remote,omitempty"`
}

type ReviewScope struct {
	Scope
	Group   string               `json:"workspace"`
	Targets []store.WorkspaceRef `json:"targets"`
}

type Feed struct {
	Revision string `json:"revision"`
	Tasks    []Task `json:"tasks"`
}
