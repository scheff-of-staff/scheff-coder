// Package sandboxclient is the service's side of the sandbox API.
package sandboxclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
)

var (
	ErrUnauthorized = errors.New("sandbox: token refused")
	ErrInvalid      = errors.New("sandbox: run refused")
	ErrExists       = errors.New("sandbox: a run with this slug exists")
	ErrFull         = errors.New("sandbox: no free slot")
	ErrNotFound     = errors.New("sandbox: no such run")
	ErrState        = errors.New("sandbox: the run's state does not allow this")
	ErrNoBundle     = errors.New("sandbox: the run produced no commits")
	ErrTooLarge     = errors.New("sandbox: the repository is larger than the sandbox accepts (SANDBOX_MAX_SOURCE_MB)")
	ErrUnreachable  = errors.New("sandbox: unreachable")
)

// Client talks to one sandbox.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// Health is the sandbox's /healthz answer.
type Health struct {
	OK            bool   `json:"ok"`
	Version       string `json:"version"`
	EngineVersion string `json:"engine_version"`
	Running       int    `json:"running"`
	MaxRuns       int    `json:"max_runs"`
	PromptVersion string `json:"prompt_version"`
}

// Health asks the sandbox how it is.
func (c *Client) Health(ctx context.Context) (Health, error) {
	var h Health
	err := c.do(ctx, http.MethodGet, "/healthz", nil, &h)
	return h, err
}

// Start begins a run.
func (c *Client) Start(ctx context.Context, spec sandbox.RunSpec) (sandbox.Status, error) {
	var st sandbox.Status
	err := c.do(ctx, http.MethodPost, "/run", spec, &st)
	return st, err
}

// Status reads a run.
func (c *Client) Status(ctx context.Context, slug string) (sandbox.Status, error) {
	var st sandbox.Status
	err := c.do(ctx, http.MethodGet, "/run/"+slug, nil, &st)
	return st, err
}

// Stop ends a run's engine.
func (c *Client) Stop(ctx context.Context, slug string) error {
	return c.do(ctx, http.MethodPost, "/run/"+slug+"/stop", nil, nil)
}

// Delete forgets a finished run; the sandbox wipes its folder.
func (c *Client) Delete(ctx context.Context, slug string) error {
	return c.do(ctx, http.MethodDelete, "/run/"+slug, nil, nil)
}

// PutSource uploads the repository the service fetched for slug's next
// run: the bundle file at path. The sandbox clones only this.
func (c *Client) PutSource(ctx context.Context, slug, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("sandbox: source: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("sandbox: source: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, strings.TrimRight(c.BaseURL, "/")+"/run/"+slug+"/source", f)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	req.ContentLength = st.Size()
	if c.Token != "" {
		req.Header.Set(sandbox.Header, c.Token)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Accept", "application/json")
	res, err := c.client().Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return statusError(res.StatusCode, raw)
	}
	return nil
}

// Bundle downloads a finished run's bundle to dst.
func (c *Client) Bundle(ctx context.Context, slug, dst string) error {
	req, err := c.request(ctx, http.MethodGet, "/run/"+slug+"/bundle", nil)
	if err != nil {
		return err
	}
	res, err := c.client().Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return statusError(res.StatusCode, raw)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, res.Body); err != nil {
		f.Close()
		return fmt.Errorf("sandbox: bundle download: %w", err)
	}
	return f.Close()
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	req, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	res, err := c.client().Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return statusError(res.StatusCode, raw)
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("sandbox: %s %s answered with something other than JSON", method, path)
		}
	}
	return nil
}

func (c *Client) request(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, rd)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	if c.Token != "" {
		req.Header.Set(sandbox.Header, c.Token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	return req, nil
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

// statusError maps the sandbox's answers to the package's errors. The
// answer's text is kept short and is the sandbox's own, never the run's.
func statusError(code int, raw []byte) error {
	var body struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &body)
	switch {
	case code == http.StatusUnauthorized:
		return ErrUnauthorized
	case code == http.StatusBadRequest:
		return fmt.Errorf("%w: %s", ErrInvalid, cut(body.Error, 200))
	case code == http.StatusNotFound && body.Error == "no commits":
		return ErrNoBundle
	case code == http.StatusNotFound:
		return ErrNotFound
	case code == http.StatusConflict && body.Error == "exists":
		return ErrExists
	case code == http.StatusConflict && body.Error == "full":
		return ErrFull
	case code == http.StatusConflict:
		return fmt.Errorf("%w: %s", ErrState, body.Error)
	case code == http.StatusRequestEntityTooLarge:
		return ErrTooLarge
	}
	return fmt.Errorf("sandbox: answered %d: %s", code, cut(string(raw), 200))
}

func cut(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
