package workitem

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

const pendingTTL = 24 * time.Hour

type Service struct {
	db               store.WorkRepository
	checkLocalOutput func(string) bool
}

func New(db store.WorkRepository) *Service {
	return &Service{db: db}
}

func NewScoped(db store.WorkRepository, checkLocalOutput func(string) bool) *Service {
	return &Service{db: db, checkLocalOutput: checkLocalOutput}
}

func (s *Service) Report(ctx context.Context, req store.WorkRequest) (store.WorkReceipt, error) {
	record, err := s.newRecord(req, false)
	if err != nil {
		return store.WorkReceipt{}, err
	}
	var receipt store.WorkReceipt
	err = s.db.Transact(ctx, func(tx store.WorkTx) error {
		if err := tx.DeleteBefore(ctx, store.WorkReceived, record.CreatedAt.Add(-pendingTTL)); err != nil {
			return err
		}
		saved, err := admit(ctx, tx, record)
		receipt = store.WorkReceipt{State: store.WorkReceived, Receipt: saved.Receipt}
		return err
	})
	if err != nil {
		return store.WorkReceipt{}, err
	}
	return receipt, nil
}

func (s *Service) Pending(ctx context.Context) ([]store.WorkPending, error) {
	cutoff := time.Now().UTC().Add(-pendingTTL)
	if err := s.db.Transact(ctx, func(tx store.WorkTx) error {
		return tx.DeleteBefore(ctx, store.WorkReceived, cutoff)
	}); err != nil {
		return nil, err
	}
	return s.db.PendingWork(ctx, cutoff)
}

// Discard forgets still-pending payloads when the collector verifies a prohibition.
func (s *Service) Discard(ctx context.Context, receipt string) error {
	if receipt == "" || !safeText(receipt, 256) {
		return ErrInvalidSource
	}
	return s.db.Transact(ctx, func(tx store.WorkTx) error {
		return tx.DeleteReceipt(ctx, receipt, store.WorkReceived)
	})
}

func (s *Service) Match(ctx context.Context, match store.WorkMatch) error {
	if err := validateMatch(match); err != nil {
		return err
	}
	if match.Receipt == "" {
		return ErrInvalidSource
	}
	return s.db.Transact(ctx, func(tx store.WorkTx) error {
		record, err := tx.ByReceipt(ctx, match.Receipt)
		if err != nil {
			return err
		}
		return s.apply(ctx, tx, record, match)
	})
}

// Supplement records a candidate found by the collector using a stable request and call identity.
func (s *Service) Supplement(ctx context.Context, req store.WorkRequest, match store.WorkMatch) error {
	if err := validateMatch(match); err != nil {
		return err
	}
	record, err := s.newRecord(req, true)
	if err != nil {
		return err
	}
	return s.db.Transact(ctx, func(tx store.WorkTx) error {
		record, err := admit(ctx, tx, record)
		if err != nil {
			return err
		}
		match.Receipt = record.Receipt
		return s.apply(ctx, tx, record, match)
	})
}

func (s *Service) newRecord(req store.WorkRequest, supplement bool) (store.WorkRecord, error) {
	if err := validateRequest(req); err != nil {
		return store.WorkRecord{}, err
	}
	req.Report = normalize(req.Report)
	requestDigest, err := digest(req)
	if err != nil {
		return store.WorkRecord{}, err
	}
	localOutputs := s.localWorkOutputs(req.CWD, req.Report, !supplement)
	var evidence any = req.Report
	if len(localOutputs) != 0 {
		evidence = struct {
			store.WorkReport
			LocalOutputs map[string]string
		}{req.Report, localOutputs}
	}
	reportDigest, err := digest(evidence)
	if err != nil {
		return store.WorkRecord{}, err
	}
	// Keep the verified paths with the admitted payload. The receipt still has to match a canonical turn.
	req.CWD = ""
	return store.WorkRecord{
		WorkPending: store.WorkPending{
			WorkRequest:  req,
			WorkReceipt:  store.WorkReceipt{State: store.WorkReceived, Receipt: rand.Text()},
			CreatedAt:    time.Now().UTC(),
			LocalOutputs: localOutputs,
		},
		RequestDigest: requestDigest,
		ReportDigest:  reportDigest,
		Locators:      outputLocators(req.Report.Outputs),
		Supplement:    supplement,
	}, nil
}

func admit(ctx context.Context, tx store.WorkTx, record store.WorkRecord) (store.WorkRecord, error) {
	saved, err := tx.ByRequest(ctx, record.RequestID)
	if errors.Is(err, store.ErrWorkNotFound) {
		return record, tx.Insert(ctx, record)
	}
	if err != nil {
		return store.WorkRecord{}, err
	}
	if saved.RequestDigest != record.RequestDigest || saved.Supplement != record.Supplement {
		return store.WorkRecord{}, store.ErrWorkConflict
	}
	return saved, nil
}

func digest(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// The daemon validates the submitting directory and each output against its work roots.
func (s *Service) localWorkOutputs(cwd string, report store.WorkReport, allowRelative bool) map[string]string {
	if !filepath.IsAbs(cwd) {
		return nil
	}
	resolve := func(value string) string {
		if strings.Contains(value, "://") {
			return ""
		}
		if !filepath.IsAbs(value) {
			value = filepath.Join(cwd, value)
		}
		path, err := filepath.EvalSymlinks(value)
		if err != nil || !filepath.IsAbs(path) || !safeText(path, 4096) {
			return ""
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || s.checkLocalOutput != nil && !s.checkLocalOutput(path) {
			return ""
		}
		return path
	}
	references := make(map[string]bool)
	for _, reference := range report.References {
		if path := resolve(reference); path != "" {
			references[path] = true
		}
	}
	outputs := make(map[string]string)
	for _, output := range report.Outputs {
		if !allowRelative && !filepath.IsAbs(output) {
			continue
		}
		if path := resolve(output); path != "" {
			if references[path] {
				outputs[output] = ""
			} else {
				outputs[output] = path
			}
		}
	}
	return outputs
}
