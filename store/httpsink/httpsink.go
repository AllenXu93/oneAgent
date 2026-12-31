// Package httpsink uploads a daemon's collected sessions to a oneagent gateway
// instead of a Postgres database. It implements store.Sink and store.CommandSource,
// so a machine behind a NAT or without database credentials can still sync and
// accept commands.
package httpsink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/gatewayhttp"
	"github.com/AllenXu93/oneAgent/store"
)

// Options configures a Sink. URL is the gateway's base address, such as
// https://gateway.example.com:8443. CA is an optional PEM file to trust in
// addition to the system roots.
type Options struct {
	URL                string
	Token              string
	CA                 string
	Machine            string
	RequireTLS         bool
	DisableCompression bool
	// Client overrides the HTTP client. Nil builds one with a two-minute timeout.
	Client *http.Client
}

// Sink is an HTTP client for the gateway's /v1/ingest endpoints.
type Sink struct {
	machine                  string
	client                   *gatewayhttp.Client
	imageRepairSupported     atomic.Bool
	summaryRevisionSupported atomic.Bool
}

// SupportsCorruptImageRepair reports whether the gateway advertised support
// for replacing legacy corrupt stored turn images on backfill.
func (s *Sink) SupportsCorruptImageRepair() bool {
	return s.imageRepairSupported.Load()
}

// SupportsSummaryRevision reports whether the last turn image or turn summary
// upload hit a gateway replica advertising monotonic summary_revision support.
func (s *Sink) SupportsSummaryRevision() bool {
	return s.summaryRevisionSupported.Load()
}

// Open validates the options and returns a Sink. It makes no network request;
// the daemon discovers a broken gateway on its first upload and retries.
func Open(opts Options) (*Sink, error) {
	client, err := gatewayhttp.New(gatewayhttp.Options{
		URL: opts.URL, Token: opts.Token, CA: opts.CA, Client: opts.Client,
		RequireTLS: opts.RequireTLS, DisableCompression: opts.DisableCompression,
	}, 2*time.Minute)
	if err != nil {
		return nil, fmt.Errorf("upload: %w", err)
	}
	if opts.Machine == "" {
		return nil, errors.New("upload: machine is required")
	}
	return &Sink{machine: opts.Machine, client: client}, nil
}

// Close releases idle connections. The daemon calls it before reopening a Sink.
func (s *Sink) Close() {
	s.client.CloseIdleConnections()
}

func (s *Sink) Heartbeat(ctx context.Context, machine string) error {
	return s.post(ctx, "/v1/ingest/heartbeat", map[string]string{"machine": machine}, nil)
}

func (s *Sink) WriteBatch(ctx context.Context, row store.Session, events []store.Event) error {
	return s.post(ctx, "/v1/ingest/sessions", struct {
		Session store.Session `json:"session"`
		Events  []store.Event `json:"events"`
	}{row, events}, nil)
}

func (s *Sink) DeleteSession(ctx context.Context, ref store.Ref) error {
	return s.post(ctx, "/v1/ingest/sessions/delete", ref, nil)
}

func (s *Sink) DeleteSessionBefore(ctx context.Context, ref store.Ref, beforeGeneration int64) error {
	return s.post(ctx, "/v1/ingest/sessions/delete", struct {
		store.Ref
		BeforeGeneration int64 `json:"before_generation,omitempty"`
	}{ref, beforeGeneration}, nil)
}

func (s *Sink) TakeoverSessionBefore(ctx context.Context, ref store.Ref, beforeGeneration int64, owner string) error {
	return s.post(ctx, "/v1/ingest/sessions/takeover", struct {
		store.Ref
		BeforeGeneration int64  `json:"before_generation,omitempty"`
		Owner            string `json:"owner"`
	}{ref, beforeGeneration, owner}, nil)
}

func (s *Sink) WriteMachine(ctx context.Context, machine string, info store.MachineInfo) error {
	return s.post(ctx, "/v1/ingest/machine", struct {
		Machine string            `json:"machine"`
		Info    store.MachineInfo `json:"info"`
	}{machine, info}, nil)
}

// Claim takes one pending command. A zero id means there is none.
func (s *Sink) Claim(ctx context.Context, machine string) (int64, []byte, error) {
	var out struct {
		ID      int64           `json:"id"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := s.post(ctx, "/v1/ingest/commands/claim", map[string]string{"machine": machine}, &out); err != nil {
		return 0, nil, err
	}
	return out.ID, out.Payload, nil
}

func (s *Sink) Finish(ctx context.Context, id int64, output, failure string) error {
	err := s.post(ctx, fmt.Sprintf("/v1/ingest/commands/%d/finish", id), map[string]string{
		"machine": s.machine, "output": output, "failure": failure,
	}, nil)
	var failureResponse *requestError
	if errors.As(err, &failureResponse) && failureResponse.Status == http.StatusNotFound {
		return store.ErrTransientResultGone
	}
	return err
}

// requestError is a non-2xx response. The body's message is kept for the log.
type requestError struct {
	Status  int
	Message string
}

func (e *requestError) Error() string {
	return fmt.Sprintf("gateway returned %d: %s", e.Status, e.Message)
}

func (s *Sink) post(ctx context.Context, path string, in, out any) error {
	resp, err := s.client.DoJSON(ctx, http.MethodPost, path, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	limit := int64(12 << 20)
	if path == "/v1/ingest/commands/claim" && resp.StatusCode/100 == 2 {
		limit = store.CommandBodyLimit + 1024
	}
	data, readErr := gatewayhttp.ReadBody(resp.Body, resp.Header.Get("Content-Encoding"), limit)
	if resp.StatusCode/100 != 2 {
		if path == "/v1/ingest/turn-images" && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed) {
			s.imageRepairSupported.Store(false)
			s.summaryRevisionSupported.Store(false)
		}
		message := strings.TrimSpace(string(data))
		var envelope struct {
			Error             string `json:"error"`
			CurrentGeneration int64  `json:"current_generation"`
			CurrentRevision   int64  `json:"current_revision"`
			Owner             string `json:"owner"`
			OwnerKnown        bool   `json:"owner_known"`
		}
		if json.Unmarshal(data, &envelope) == nil {
			if resp.StatusCode == http.StatusConflict && envelope.CurrentGeneration > 0 {
				return &store.StaleGenerationError{
					CurrentGeneration: envelope.CurrentGeneration,
					Owner:             envelope.Owner,
					OwnerKnown:        envelope.OwnerKnown,
				}
			}
			if resp.StatusCode == http.StatusConflict && envelope.CurrentRevision > 0 {
				return &store.StaleSummaryRevisionError{
					CurrentRevision: envelope.CurrentRevision,
				}
			}
			if envelope.Error != "" {
				message = envelope.Error
			}
		}
		if message == "" {
			message = http.StatusText(resp.StatusCode)
		}
		if path == "/v1/ingest/sessions/takeover" && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented) {
			return fmt.Errorf("%w: %s", store.ErrOwnerTakeoverUnsupported, message)
		}
		return &requestError{Status: resp.StatusCode, Message: message}
	}
	if readErr != nil {
		return readErr
	}
	if path == "/v1/ingest/heartbeat" || path == "/v1/ingest/turn-images" {
		s.imageRepairSupported.Store(resp.Header.Get("X-OneAgent-Image-Repair") == "1")
	}
	if path == "/v1/ingest/turn-images" || path == "/v1/ingest/turn-results" {
		s.summaryRevisionSupported.Store(resp.Header.Get("X-OneAgent-Summary-Revision") == "1")
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (s *Sink) WriteCompletion(ctx context.Context, e store.TurnCompletion) error {
	return s.notificationPost(ctx, "/v1/ingest/completions", e)
}

func (s *Sink) LinkCompletionEvents(ctx context.Context, links store.CompletionLinks) error {
	return s.notificationPost(ctx, "/v1/ingest/completion-links", links)
}

func (s *Sink) notificationPost(ctx context.Context, path string, payload any) error {
	err := s.post(ctx, path, payload, nil)
	var failure *requestError
	if errors.As(err, &failure) && (failure.Status == 404 || failure.Status == 405 || failure.Status == 501) {
		return store.ErrNotificationsUnavailable
	}
	return err
}
