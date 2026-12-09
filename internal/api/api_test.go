package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

const readerFixture = `---
type: project
kind: coding
coding_status: proposed
status: active
created: 2026-12-07T09:00:00Z
repo: scheff-of-staff/scheff-reader
base: main
budget_usd: 5
spend_usd: 0
time_limit_min: 60
model: coding-best
---

# Reader: Undo on a collapsed card

## Request

Add an Undo affordance after a card is collapsed.

## Log

- **2026-12-07T09:00:00Z** — coder: proposed · file
`

const hubFixture = `---
kind: coding
coding_status: review
status: active
created: 2026-12-07T11:00:00Z
repo: scheff-of-staff/scheff-of-staff
base: main
branch: coder/hub-tidy
budget_usd: 5
spend_usd: 0.42
time_limit_min: 60
model: coding-best
pr_url: https://github.com/scheff-of-staff/scheff-of-staff/pull/99
pr_number: 99
commits: 3
files_changed: 5
---

# Hub: tidy

## Request

Tidy the Makefile help text, keeping every target.

## Log
`

var fixedNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

type harness struct {
	vault   *vaultfs.Vault
	svc     Service
	mux     *http.ServeMux
	queued  []string
	sandbox string
}

func newHarness(t *testing.T, files map[string]string) *harness {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, vaultfs.ProjectsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	v := vaultfs.New(root)
	v.Now = func() time.Time { return fixedNow }
	cfg, err := config.Parse([]byte(`{"repos": [{"name": "scheff-of-staff/scheff-reader", "check": ["make check"]},
		{"name": "scheff-of-staff/scheff-of-staff", "check": ["make test"]}], "max_runs": 2}`))
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{vault: v, sandbox: "unconfigured"}
	h.svc = Service{
		Vault:   v,
		Config:  cfg,
		Enqueue: func(slug string) bool { h.queued = append(h.queued, slug); return true },
		Tokens:  []string{"svc-token", "dash-token"},
		Version: "test",
		Logger:  slog.New(slog.NewTextHandler(discard{}, nil)),
		State:   func() ([]string, int) { return []string{"busy"}, 3 },
		Sandbox: func() string { return h.sandbox },
		Now:     func() time.Time { return fixedNow },
	}
	h.reregister()
	return h
}

// reregister serves h.svc afresh, after a test changed it.
func (h *harness) reregister() {
	h.mux = http.NewServeMux()
	h.svc.Register(h.mux)
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func (h *harness) do(method, path, token string, body any) (*httptest.ResponseRecorder, map[string]any) {
	var buf bytes.Buffer
	if s, ok := body.(string); ok {
		buf.WriteString(s)
	} else if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	if token != "" {
		req.Header.Set("X-Coder-Token", token)
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func TestAuth_RejectsMissingAndWrongTokens(t *testing.T) {
	h := newHarness(t, map[string]string{"reader": readerFixture})
	for _, tok := range []string{"", "wrong", "svc-token "} {
		if rec, _ := h.do("GET", "/tasks", tok, nil); rec.Code != 401 {
			t.Fatalf("token %q: %d", tok, rec.Code)
		}
		if rec, _ := h.do("POST", "/approve", tok, map[string]string{"slug": "reader"}); rec.Code != 401 {
			t.Fatalf("approve with token %q: %d", tok, rec.Code)
		}
		if rec, _ := h.do("POST", "/propose", tok, map[string]string{"title": "x", "repo": "scheff-of-staff/scheff-reader", "prompt": strings.Repeat("y", 30)}); rec.Code != 401 {
			t.Fatalf("propose with token %q: %d", tok, rec.Code)
		}
	}
	if p, _ := h.vault.Load("reader"); p.Status != vaultfs.StatusProposed {
		t.Fatal("an unauthenticated approve changed the project")
	}
	if len(h.queued) != 0 || h.vault.Exists("x") {
		t.Fatal("an unauthenticated request had an effect")
	}
	for _, tok := range []string{"svc-token", "dash-token"} {
		if rec, _ := h.do("GET", "/tasks", tok, nil); rec.Code != 200 {
			t.Fatalf("token %q: %d", tok, rec.Code)
		}
	}
	if rec, _ := h.do("GET", "/healthz", "", nil); rec.Code != 200 {
		t.Fatalf("healthz needs no token, got %d", rec.Code)
	}
}

func TestPropose_CreatesAProposedProject(t *testing.T) {
	h := newHarness(t, nil)
	prompt := "Add an Undo affordance after a card is collapsed.\n\n## Acceptance\n\n- the card comes back"
	rec, out := h.do("POST", "/propose", "dash-token", map[string]any{
		"title": "Reader: Undo on a collapsed card", "repo": "scheff-of-staff/scheff-reader", "prompt": prompt})
	if rec.Code != 201 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body.String())
	}
	if out["slug"] != "reader-undo-on-a-collapsed-card" || out["coding_status"] != "proposed" || out["base"] != "main" ||
		out["budget_usd"] != 5.0 || out["time_limit_min"] != 60.0 {
		t.Fatalf("response %v", out)
	}
	p, err := h.vault.Load("reader-undo-on-a-collapsed-card")
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != vaultfs.StatusProposed || p.Repo != "scheff-of-staff/scheff-reader" || p.Base != "main" || p.Model != "coding-best" ||
		p.BudgetUSD != 5 || p.TimeLimitMin != 60 || p.Request != prompt || p.Title != "Reader: Undo on a collapsed card" {
		t.Fatalf("project %+v", p)
	}
	raw, _ := os.ReadFile(filepath.Join(h.vault.Root, "04_Projects", "reader-undo-on-a-collapsed-card.md"))
	logPart := string(raw)[strings.Index(string(raw), "## Log"):]
	if !strings.Contains(logPart, "proposed · form") || strings.Contains(logPart, "Undo affordance") {
		t.Fatalf("log: %s", logPart)
	}
	if len(h.queued) != 0 {
		t.Fatal("propose must not queue anything")
	}
	// Explicit slug, base, budget and time limit; the hub repository.
	rec, out = h.do("POST", "/propose", "svc-token", map[string]any{"slug": "hub-help", "title": "Hub help", "repo": "scheff-of-staff/scheff-of-staff",
		"base": "release/1", "prompt": strings.Repeat("Tidy the help. ", 5), "budget_usd": 2.5, "time_limit_min": 30})
	if rec.Code != 201 || out["slug"] != "hub-help" || out["base"] != "release/1" || out["budget_usd"] != 2.5 || out["time_limit_min"] != 30.0 {
		t.Fatalf("explicit propose: %d %v", rec.Code, out)
	}
}

func TestPropose_RejectsBadInput(t *testing.T) {
	h := newHarness(t, map[string]string{"reader": readerFixture})
	good := map[string]any{"title": "A task", "repo": "scheff-of-staff/scheff-reader", "prompt": strings.Repeat("do it ", 5)}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for kk, vv := range good {
			m[kk] = vv
		}
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
		return m
	}
	cases := map[string]struct {
		body any
		code int
	}{
		"unknown repo":     {with("repo", "scheff-of-staff/other"), 400},
		"short prompt":     {with("prompt", "short"), 400},
		"no title":         {with("title", nil), 400},
		"blank title":      {with("title", "   "), 400},
		"long title":       {with("title", strings.Repeat("t", 201)), 400},
		"bad slug":         {with("slug", "Bad Slug"), 400},
		"slug traversal":   {with("slug", "../x"), 400},
		"title no slug":    {with("title", "###"), 400},
		"budget over":      {with("budget_usd", 99), 400},
		"base bad":         {with("base", "a b"), 400},
		"existing slug":    {with("slug", "reader"), 409},
		"not json":         {"{", 400},
		"wrong types":      {`{"title": 5}`, 400},
		"body too large":   {`{"title": "` + strings.Repeat("x", 70000) + `"}`, 400},
		"unknown json key": {with("prompts", "x"), 400},
	}
	for name, c := range cases {
		rec, out := h.do("POST", "/propose", "dash-token", c.body)
		if rec.Code != c.code {
			t.Errorf("%s: code %d (want %d): %s", name, rec.Code, c.code, rec.Body.String())
		}
		if _, ok := out["error"]; !ok {
			t.Errorf("%s: no error message", name)
		}
	}
	if h.vault.Exists("a-task") {
		t.Fatal("a refused proposal was written")
	}
	if p, _ := h.vault.Load("reader"); p.Request != "Add an Undo affordance after a card is collapsed." {
		t.Fatal("an existing project was overwritten")
	}
}

func TestApprove_MovesProposedToApprovedOnce(t *testing.T) {
	h := newHarness(t, map[string]string{
		"reader":   readerFixture,
		"hub":      hubFixture,
		"research": strings.Replace(readerFixture, "kind: coding", "kind: research", 1),
	})
	rec, out := h.do("POST", "/approve", "dash-token", map[string]string{"slug": "reader"})
	if rec.Code != 200 || out["coding_status"] != "approved" || out["queued"] != true || out["slug"] != "reader" {
		t.Fatalf("approve: %d %v", rec.Code, out)
	}
	if strings.Join(h.queued, ",") != "reader" {
		t.Fatalf("queued %v", h.queued)
	}
	p, _ := h.vault.Load("reader")
	if p.Status != vaultfs.StatusApproved || p.FM["approved_at"] != "2026-12-07T12:00:00Z" {
		t.Fatalf("project after approve: %q %q", p.Status, p.FM["approved_at"])
	}
	raw, _ := os.ReadFile(filepath.Join(h.vault.Root, "04_Projects", "reader.md"))
	if !strings.Contains(string(raw), "— coder: approved · dashboard\n") {
		t.Fatalf("log: %s", raw)
	}
	for name, c := range map[string]struct {
		slug string
		code int
	}{
		"again":    {"reader", 409},
		"review":   {"hub", 409},
		"missing":  {"nope", 404},
		"research": {"research", 404},
		"bad slug": {"../reader", 400},
	} {
		if rec, _ := h.do("POST", "/approve", "dash-token", map[string]string{"slug": c.slug}); rec.Code != c.code {
			t.Errorf("%s: %d (want %d)", name, rec.Code, c.code)
		}
	}
	if rec, _ := h.do("POST", "/approve", "dash-token", "{"); rec.Code != 400 {
		t.Errorf("bad json: %d", rec.Code)
	}
	if len(h.queued) != 1 {
		t.Fatalf("refusals queued something: %v", h.queued)
	}
}

func TestTasks_ListsEveryCodingProjectNewestFirst(t *testing.T) {
	h := newHarness(t, map[string]string{
		"reader":   readerFixture,
		"hub":      hubFixture,
		"research": strings.Replace(readerFixture, "kind: coding", "kind: research", 1),
	})
	rec, out := h.do("GET", "/tasks", "dash-token", nil)
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	tasks, _ := out["tasks"].([]any)
	if len(tasks) != 2 {
		t.Fatalf("tasks %v", out)
	}
	first, _ := tasks[0].(map[string]any)
	second, _ := tasks[1].(map[string]any)
	if first["slug"] != "hub" || second["slug"] != "reader" {
		t.Fatalf("order: %v %v", first["slug"], second["slug"])
	}
	if first["coding_status"] != "review" || first["status"] != "active" || first["branch"] != "coder/hub-tidy" ||
		first["pr_url"] != "https://github.com/scheff-of-staff/scheff-of-staff/pull/99" || first["pr_number"] != "99" ||
		first["spend_usd"] != 0.42 || first["commits"] != "3" || first["files_changed"] != "5" || first["title"] != "Hub: tidy" {
		t.Fatalf("hub task %v", first)
	}
	if _, ok := second["pr_url"]; ok {
		t.Fatalf("empty fields must be omitted: %v", second)
	}
	if second["budget_usd"] != 5.0 || second["time_limit_min"] != 60.0 || second["repo"] != "scheff-of-staff/scheff-reader" {
		t.Fatalf("reader task %v", second)
	}
	for _, task := range tasks {
		if _, ok := task.(map[string]any)["request"]; ok {
			t.Fatal("the prompt must not be in the list")
		}
	}
}

func TestHealthz_ReportsVersionSlotsAndQueue(t *testing.T) {
	h := newHarness(t, map[string]string{"reader": readerFixture})
	h.sandbox = "unreachable"
	rec, out := h.do("GET", "/healthz", "", nil)
	if rec.Code != 200 || out["ok"] != true || out["version"] != "test" || out["max_runs"] != 2.0 || out["pending"] != 3.0 ||
		out["sandbox"] != "unreachable" || out["model"] != "coding-best" || out["repos"] != 2.0 {
		t.Fatalf("healthz %v", out)
	}
	running, _ := out["running"].([]any)
	if len(running) != 1 || running[0] != "busy" {
		t.Fatalf("running %v", out["running"])
	}
}

func TestDashboardToken(t *testing.T) {
	if tok, why := DashboardToken("svc", ""); tok != "" || why == "" {
		t.Fatalf("empty: %q %q", tok, why)
	}
	if tok, why := DashboardToken("svc", "svc"); tok != "" || why == "" {
		t.Fatalf("same as service: %q %q", tok, why)
	}
	if tok, why := DashboardToken("svc", "dash"); tok != "dash" || why != "" {
		t.Fatalf("distinct: %q %q", tok, why)
	}
}
