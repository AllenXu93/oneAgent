// Package gatewayhttp shares the gateway transport between readers and uploaders.
package gatewayhttp

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Options describes one gateway connection. CA adds a PEM file to the system
// roots. Client, if supplied, provides its own transport, trust and timeout.
type Options struct {
	URL                string
	Token              string
	CA                 string
	RequireTLS         bool
	DisableCompression bool
	Client             *http.Client
}

// Client sends authenticated requests to one configured gateway.
type Client struct {
	*http.Client
	base               string
	token              string
	disableCompression bool
	requestEncoding    atomic.Pointer[string]
}

// New validates the connection without making a network request.
func New(opts Options, timeout time.Duration) (*Client, error) {
	u, err := url.Parse(opts.URL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("url must be an http or https address")
	}
	if opts.RequireTLS && u.Scheme != "https" {
		return nil, errors.New("require_tls needs an https:// gateway URL")
	}
	if opts.Token == "" {
		return nil, errors.New("token is required")
	}
	var client http.Client
	if opts.Client != nil {
		client = *opts.Client
	} else {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		if opts.CA != "" {
			pem, err := os.ReadFile(opts.CA)
			if err != nil {
				return nil, fmt.Errorf("read ca: %w", err)
			}
			roots, err := x509.SystemCertPool()
			if err != nil || roots == nil {
				roots = x509.NewCertPool()
			}
			if !roots.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("%s holds no certificate", opts.CA)
			}
			transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		}
		client = http.Client{Transport: transport, Timeout: timeout}
	}
	// A redirect can replay the bearer token and the entire session body.
	// Apply the same origin check to WebSocket upgrade requests.
	check := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != u.Scheme || !strings.EqualFold(req.URL.Host, u.Host) {
			return errors.New("refusing redirect outside the configured gateway origin")
		}
		if check != nil {
			return check(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &Client{
		Client: &client, base: strings.TrimRight(opts.URL, "/"), token: opts.Token,
		disableCompression: opts.DisableCompression,
	}, nil
}

// BaseURL and Authorization are also used for WebSocket handshakes.
func (c *Client) BaseURL() string          { return c.base }
func (c *Client) Authorization() string    { return "Bearer " + c.token }
func (c *Client) CompressionEnabled() bool { return !c.disableCompression }

// DoJSON learns request compression support from normal API responses. The
// daemon's heartbeat precedes its first batch. Never replay a write to probe.
func (c *Client) DoJSON(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var reader io.Reader
	var encoding string
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		if preferred := c.requestEncoding.Load(); preferred != nil {
			var compressed bool
			switch *preferred {
			case SessionEncoding:
				data, compressed = EncodeSession(data)
			case "gzip":
				if len(data) >= 1024 {
					data, compressed = compress(data)
				}
			}
			if compressed {
				encoding = *preferred
			}
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", c.Authorization())
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if encoding != "" {
		req.Header.Set("Content-Encoding", encoding)
	}
	if c.disableCompression {
		req.Header.Set("Accept-Encoding", "identity")
	} else {
		req.Header.Set("Accept-Encoding", SupportedEncodings)
	}
	resp, err := c.Do(req)
	if err == nil && !c.disableCompression {
		next := PreferredEncoding(resp.Header.Get("Accept-Encoding"))
		c.requestEncoding.Store(&next)
	}
	return resp, err
}

var writers = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	return w
}}

func compress(data []byte) ([]byte, bool) {
	var buf bytes.Buffer
	w := writers.Get().(*gzip.Writer)
	w.Reset(&buf)
	_, err := w.Write(data)
	closeErr := w.Close()
	w.Reset(io.Discard)
	writers.Put(w)
	if err != nil || closeErr != nil || buf.Len() >= len(data) {
		return data, false
	}
	return buf.Bytes(), true
}
