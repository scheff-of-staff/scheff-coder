// Package litellm manages the gateway's virtual keys for the coding
// agent: one key per run, with the run's budget as its cap and the run's
// time limit as its life, deleted when the run ends. The gateway is where
// the money limit holds, whatever the engine does.
package litellm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/usage"
)

// ErrGateway wraps every answer that is not what was asked for.
var ErrGateway = errors.New("gateway")

// Client talks to one LiteLLM instance with a key allowed to manage keys.
type Client struct {
	BaseURL string
	Key     string
	HTTP    *http.Client
}

// KeySpec describes the key a run gets.
type KeySpec struct {
	Alias     string
	BudgetUSD float64
	Duration  string // LiteLLM's form: "75m", "2h"
	Models    []string
	Metadata  map[string]string
	// Tags are the run's usage labels, stored in the key's metadata: the
	// gateway adds a key's metadata tags to every call made with it.
	Tags []string
}

var durationRe = regexp.MustCompile(`^[0-9]+(s|m|h|d)$`)

// Validate refuses a spec that would make a key without a cap.
func (s KeySpec) Validate() error {
	switch {
	case strings.TrimSpace(s.Alias) == "":
		return errors.New("key alias: empty")
	case s.BudgetUSD <= 0:
		return errors.New("key budget: must be positive")
	case len(s.Models) == 0:
		return errors.New("key models: at least one")
	case !durationRe.MatchString(s.Duration):
		return errors.New("key duration: a number and s, m, h or d")
	}
	for _, t := range s.Tags {
		if !usage.ValidTag(t) {
			return fmt.Errorf("key tags: %q is not a usage tag", t)
		}
	}
	return nil
}

// Key is a generated key. Its value is a secret: it goes to the sandbox
// by request body and to the engine by environment, and nowhere else.
type Key struct {
	Key   string
	Alias string
}

// Generate creates a key for one run.
func (c *Client) Generate(ctx context.Context, spec KeySpec) (Key, error) {
	if err := spec.Validate(); err != nil {
		return Key{}, err
	}
	body := map[string]any{"max_budget": spec.BudgetUSD, "duration": spec.Duration, "models": spec.Models, "key_alias": spec.Alias}
	if len(spec.Metadata) > 0 || len(spec.Tags) > 0 {
		meta := make(map[string]any, len(spec.Metadata)+1)
		for k, v := range spec.Metadata {
			meta[k] = v
		}
		if len(spec.Tags) > 0 {
			meta["tags"] = spec.Tags
		}
		body["metadata"] = meta
	}
	var out struct {
		Key string `json:"key"`
	}
	if err := c.do(ctx, http.MethodPost, "/key/generate", "", body, &out, nil); err != nil {
		return Key{}, err
	}
	if out.Key == "" {
		return Key{}, fmt.Errorf("%w: /key/generate answered without a key", ErrGateway)
	}
	return Key{Key: out.Key, Alias: spec.Alias}, nil
}

// Spend reads what a key has spent. The gateway writes spend in batches,
// so right after the last call it may still have nothing: known is false
// then, and the caller may ask again.
func (c *Client) Spend(ctx context.Context, key string) (spend float64, known bool, err error) {
	var out struct {
		Info struct {
			Spend *float64 `json:"spend"`
		} `json:"info"`
	}
	if err := c.do(ctx, http.MethodGet, "/key/info", "key="+url.QueryEscape(key), nil, &out, []string{key}); err != nil {
		return 0, false, err
	}
	if out.Info.Spend == nil {
		return 0, false, nil
	}
	return *out.Info.Spend, true, nil
}

// Delete removes a key.
func (c *Client) Delete(ctx context.Context, key string) error {
	return c.do(ctx, http.MethodPost, "/key/delete", "", map[string]any{"keys": []string{key}}, nil, []string{key})
}

// do sends one request. Errors name the method, the path and the status,
// never the query (it may hold a key) and never any secret in the body.
func (c *Client) do(ctx context.Context, method, path, query string, body, out any, secrets []string) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	u := strings.TrimRight(c.BaseURL, "/") + path
	if query != "" {
		u += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return fmt.Errorf("%w: %s %s: %v", ErrGateway, method, path, scrub(err.Error(), append(secrets, c.Key)))
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.client().Do(req)
	if err != nil {
		return fmt.Errorf("%w: %s %s: %v", ErrGateway, method, path, scrub(err.Error(), append(secrets, c.Key)))
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("%w: %s %s answered %d: %s", ErrGateway, method, path, res.StatusCode, scrub(cut(string(raw), 200), append(secrets, c.Key)))
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%w: %s %s answered with something other than JSON", ErrGateway, method, path)
		}
	}
	return nil
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func scrub(s string, secrets []string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[key]")
		}
	}
	return s
}

func cut(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
