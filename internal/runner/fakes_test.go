package runner

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// gateway stands in for LiteLLM's key management.
type gateway struct {
	mu           sync.Mutex
	srv          *httptest.Server
	generated    []map[string]any
	deleted      []string
	spend        any // a number, or nil for "not written yet"
	failGenerate bool
	n            int
}

func newGateway(t *testing.T) *gateway {
	t.Helper()
	g := &gateway{spend: 0.0195}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer sk-master" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /key/generate":
			if g.failGenerate {
				w.WriteHeader(500)
				_, _ = io.WriteString(w, `{"error":"down"}`)
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			g.generated = append(g.generated, body)
			g.n++
			_ = json.NewEncoder(w).Encode(map[string]any{"key": "sk-run-" + strings.Repeat("x", g.n), "key_alias": body["key_alias"]})
		case "GET /key/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"info": map[string]any{"spend": g.spend}})
		case "POST /key/delete":
			var body struct {
				Keys []string `json:"keys"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			g.deleted = append(g.deleted, body.Keys...)
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *gateway) snapshot() (generated []map[string]any, deleted []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]map[string]any(nil), g.generated...), append([]string(nil), g.deleted...)
}

// hub stands in for GitHub's API: installation tokens and pull requests.
// tokens counts the tokens that can write (a push's); reads the read-only
// ones the service clones with, and readPerms what each asked for.
type hub struct {
	mu        sync.Mutex
	srv       *httptest.Server
	tokens    int
	reads     int
	readPerms []map[string]any
	prs       []map[string]any
	failPR    bool
	// noDrafts answers a draft as GitHub does where a repository has no
	// draft pull requests.
	noDrafts bool
	// comments are the bodies posted on pull request 7.
	comments []string
}

var appKey = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

func newHub(t *testing.T) *hub {
	t.Helper()
	h := &hub{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/app/installations/77/access_tokens":
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ey") {
				w.WriteHeader(401)
				return
			}
			var body struct {
				Permissions map[string]any `json:"permissions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Permissions["contents"] == "write" {
				h.tokens++
			} else {
				h.reads++
				h.readPerms = append(h.readPerms, body.Permissions)
			}
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_fake_installation_token", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
		case r.Method == "POST" && r.URL.Path == "/repos/scheff-of-staff/scheff-reader/pulls":
			if r.Header.Get("Authorization") != "Bearer ghs_fake_installation_token" {
				w.WriteHeader(401)
				return
			}
			if h.failPR {
				w.WriteHeader(422)
				_, _ = io.WriteString(w, `{"message":"Validation Failed"}`)
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if h.noDrafts && body["draft"] == true {
				w.WriteHeader(422)
				_, _ = io.WriteString(w, `{"message":"Validation Failed","errors":[{"message":"Draft pull requests are not supported in this repository."}]}`)
				return
			}
			h.prs = append(h.prs, body)
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "html_url": "https://github.test/scheff-of-staff/scheff-reader/pull/7"})
		case r.Method == "POST" && r.URL.Path == "/repos/scheff-of-staff/scheff-reader/issues/7/comments":
			if r.Header.Get("Authorization") != "Bearer ghs_fake_installation_token" {
				w.WriteHeader(401)
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			text, _ := body["body"].(string)
			h.comments = append(h.comments, text)
			w.WriteHeader(201)
			_, _ = io.WriteString(w, `{"id":1}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *hub) commentsPosted() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.comments...)
}

func (h *hub) readSnapshot() (reads int, perms []map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads, append([]map[string]any(nil), h.readPerms...)
}

func (h *hub) snapshot() (tokens int, prs []map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tokens, append([]map[string]any(nil), h.prs...)
}
