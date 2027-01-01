//go:build darwin || linux

package session

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// Sync the owning CLI first. A driver without a reversible archive operation
// keeps the existing oneAgent-only behavior. Never substitute deletion.
func archiveNative(ctx context.Context, s Session, env []string, archived bool) error {
	return archiveAt(ctx, s, env, archived, "")
}
func archiveAt(ctx context.Context, s Session, env []string, archived bool, root string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d, err := engine.Lookup(s.Engine)
	if err != nil {
		return err
	}
	a, ok := d.(engine.SessionArchiver)
	if !ok {
		return nil
	}
	if s.Active != nil || len(s.Queue) != 0 || s.Status == StatusInProgress || s.Status == StatusHeld {
		return fmt.Errorf("%w: 会话仍在执行，请稍后再试", engine.ErrSessionBusy)
	}
	if s.NativeID == "" {
		return nil
	}
	if strings.EqualFold(s.NativeID, s.ForkedFrom) {
		return errors.New("不能把分叉来源作为归档目标")
	}
	target := engine.ArchiveTarget{Root: root, NativeID: s.NativeID, Bin: s.Binary, Env: engine.MergeEnv(env, s.Env)}
	return a.SetArchived(ctx, target, archived)
}

// Archive puts a managed session away, or restores it, without stopping a turn.
func (m *Manager) Archive(ctx context.Context, id string, archived bool) (Session, error) {
	s, err := readSession(m.root, id)
	if err != nil {
		return Session{}, err
	}
	return m.archiveManaged(ctx, s, archived)
}

func (m *Manager) archiveManaged(ctx context.Context, s Session, archived bool) (Session, error) {
	// Do not hold the metadata lock across an external CLI call. Repeating the
	// same setting also repairs an older oneAgent-only archive.
	if s.NativeID != "" {
		lock, err := m.AcquireTerminal(s.Engine, s.NativeID)
		if err != nil {
			return Session{}, err
		}
		defer lock.Close()
		current, err := readSession(m.root, s.ID)
		if err != nil {
			return Session{}, err
		}
		if current.NativeID != s.NativeID || current.Engine != s.Engine {
			return Session{}, errors.New("归档目标已变化，请刷新后重试")
		}
		s = current
	}
	if err := archiveAt(ctx, s, m.workerEnv(s), archived, m.opts.Config.SessionRoot(s.Engine, "")); err != nil {
		return Session{}, err
	}
	return writeMetadata(m.root, s.ID, func(current *Session) (bool, error) {
		if current.Engine != s.Engine || current.NativeID != s.NativeID {
			return false, errors.New("归档目标已变化，请刷新后重试")
		}
		if current.Archived == archived {
			return false, nil
		}
		current.Archived = archived
		return true, nil
	})
}

// ArchiveLocal runs on the owning machine. A native key must refer to an
// existing local row before it can be forwarded to any CLI.
func (m *Manager) ArchiveLocal(ctx context.Context, db *local.Store, managedID string, key local.Key, archived bool) (Session, error) {
	if managedID != "" {
		found, err := m.Archive(ctx, managedID, archived)
		if err != nil {
			return Session{}, err
		}
		if db != nil && found.NativeID != "" {
			// A new managed conversation may not have been collected yet.
			err = db.SetArchived(ctx, local.Key{Engine: found.Engine, NativeID: found.NativeID}, archived)
			if errors.Is(err, local.ErrSessionNotCollected) {
				err = nil
			}
		}
		return found, err
	}
	if db == nil {
		return Session{}, errors.New("没有本地采集库")
	}
	row, err := db.GetSession(ctx, store.Ref{Engine: key.Engine, NativeID: key.NativeID})
	if err != nil {
		return Session{}, err
	}
	if row.ManagedID != "" {
		s, e := readSession(m.root, row.ManagedID)
		if e != nil {
			return Session{}, e
		}
		if s.Engine != key.Engine || s.NativeID != key.NativeID {
			return Session{}, errors.New("托管会话与采集记录不匹配")
		}
		if _, err = m.archiveManaged(ctx, s, archived); err != nil {
			return Session{}, err
		}
	} else {
		lock, err := m.AcquireTerminal(key.Engine, key.NativeID)
		if err != nil {
			return Session{}, err
		}
		defer lock.Close()
		if err = archiveAt(ctx, Session{Engine: key.Engine, NativeID: key.NativeID, Status: row.Status}, m.sessionEnv(), archived, m.opts.Config.SessionRoot(key.Engine, "")); err != nil {
			return Session{}, err
		}
	}
	return Session{}, db.SetArchived(ctx, key, archived)
}
