// Package projectstest is a fake GitHub for the maker App's tests, here
// and in the API's.
package projectstest

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// Pinned are the routes Create may call: a token per step, read a
// repository, create one, read and write a file, read and put a branch
// protection. Any other call fails the test.
var Pinned = []*regexp.Regexp{
	regexp.MustCompile(`^POST /app/installations/77/access_tokens$`),
	regexp.MustCompile(`^GET /repos/my-org/[a-z0-9-]+$`),
	regexp.MustCompile(`^POST /orgs/my-org/repos$`),
	regexp.MustCompile(`^GET /repos/my-org/[a-z0-9-]+/contents/[A-Za-z0-9_./-]+$`),
	regexp.MustCompile(`^PUT /repos/my-org/[a-z0-9-]+/contents/[A-Za-z0-9_./-]+$`),
	regexp.MustCompile(`^GET /repos/my-org/[a-z0-9-]+/branches/main/protection$`),
	regexp.MustCompile(`^PUT /repos/my-org/[a-z0-9-]+/branches/main/protection$`),
}

// TokenReq is one access_tokens request: the permission it asked for and
// the repositories it was limited to.
type TokenReq struct {
	Perms map[string]string `json:"permissions"`
	Repos []string          `json:"repositories"`
}

// Repo is one repository the fake holds.
type Repo struct {
	Files     map[string]string
	Protected bool
}

// GitHub is a fake api.github.com for the maker App: an installation
// 77 that hands out tokens, an organisation my-org, repositories made
// through the API. Routes outside Pinned fail the test.
type GitHub struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex
	// Repos by name (without the owner).
	Repos  map[string]*Repo
	tokens []TokenReq
	calls  []string
	// FailOnce answers 500 that many times to "METHOD path".
	FailOnce map[string]int
	n        int
}

// New starts the fake; it closes with the test.
func New(t *testing.T) *GitHub {
	t.Helper()
	f := &GitHub{t: t, Repos: map[string]*Repo{}, FailOnce: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *GitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := r.Method + " " + r.URL.Path
	f.calls = append(f.calls, call)
	ok := false
	for _, re := range Pinned {
		if re.MatchString(call) {
			ok = true
		}
	}
	if !ok {
		f.t.Errorf("a route Create may not call: %s", call)
		w.WriteHeader(500)
		return
	}
	if n := f.FailOnce[call]; n > 0 {
		f.FailOnce[call] = n - 1
		w.WriteHeader(500)
		_, _ = io.WriteString(w, `{"message":"flaky"}`)
		return
	}
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch {
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ey") {
			f.t.Errorf("access_tokens without the App's JWT")
		}
		var tr TokenReq
		_ = json.Unmarshal(body, &tr)
		f.tokens = append(f.tokens, tr)
		f.n++
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_step" + strings.Repeat("x", f.n), "expires_at": time.Now().Add(time.Hour)})
		return
	case !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_"):
		f.t.Errorf("%s without an installation token", call)
		w.WriteHeader(401)
		return
	case r.Method == "GET" && len(parts) == 3: // /repos/owner/name
		if _, ok := f.Repos[parts[2]]; !ok {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"name": parts[2], "default_branch": "main"})
	case r.Method == "POST" && parts[0] == "orgs":
		var b map[string]any
		_ = json.Unmarshal(body, &b)
		name, _ := b["name"].(string)
		if b["private"] != true || b["auto_init"] != false || name == "" {
			f.t.Errorf("create body = %s", body)
		}
		if _, dup := f.Repos[name]; dup {
			w.WriteHeader(422)
			_, _ = io.WriteString(w, `{"message":"name already exists on this account"}`)
			return
		}
		f.Repos[name] = &Repo{Files: map[string]string{}}
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(map[string]any{"html_url": "https://github.com/my-org/" + name, "default_branch": "main"})
	case parts[3] == "contents":
		repo := f.Repos[parts[2]]
		path := strings.Join(parts[4:], "/")
		if repo == nil {
			w.WriteHeader(404)
			return
		}
		if r.Method == "GET" {
			if _, ok := repo.Files[path]; !ok {
				w.WriteHeader(404)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"path": path})
			return
		}
		var b struct {
			Message, Content, Branch string
		}
		_ = json.Unmarshal(body, &b)
		raw, err := base64.StdEncoding.DecodeString(b.Content)
		if err != nil || b.Message == "" || b.Branch != "main" {
			f.t.Errorf("put %s: %s", path, body)
		}
		repo.Files[path] = string(raw)
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"content":{}}`)
	case parts[3] == "branches":
		repo := f.Repos[parts[2]]
		if repo == nil || len(repo.Files) == 0 {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"message":"Branch not found"}`)
			return
		}
		if r.Method == "GET" {
			if !repo.Protected {
				w.WriteHeader(404)
				_, _ = io.WriteString(w, `{"message":"Branch not protected"}`)
				return
			}
			_, _ = io.WriteString(w, `{"enforce_admins":{"enabled":true}}`)
			return
		}
		var b map[string]any
		_ = json.Unmarshal(body, &b)
		if b["enforce_admins"] != true || b["allow_force_pushes"] != false || b["allow_deletions"] != false {
			f.t.Errorf("protection body = %s", body)
		}
		repo.Protected = true
		_, _ = io.WriteString(w, `{}`)
	default:
		f.t.Errorf("unhandled %s", call)
		w.WriteHeader(500)
	}
}

// URL is the fake's address, for the App's BaseURL.
func (f *GitHub) URL() string { return f.srv.URL }

// Snapshot copies the calls so far and the tokens asked for.
func (f *GitHub) Snapshot() ([]string, []TokenReq) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...), append([]TokenReq(nil), f.tokens...)
}
