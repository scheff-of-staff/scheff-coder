package runner

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/bundle"
	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/github"
	"github.com/scheff-of-staff/scheff-coder/internal/litellm"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
	"github.com/scheff-of-staff/scheff-coder/internal/sandboxclient"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// rig is a whole run's worth of stand-ins: the fixture repository (GitHub
// as a clone and push target), a real sandbox with a fake engine, a fake
// gateway and a fake GitHub API, and a vault in a temporary folder.
type rig struct {
	f   *sandboxtest.Fixture
	v   *vaultfs.Vault
	cfg *config.Config
	gw  *gateway
	gh  *hub
	sbx *sandbox.Manager
	r   *Runner
}

func newRig(t *testing.T, body string, checks []string) *rig {
	t.Helper()
	f := sandboxtest.NewFixture(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, vaultfs.ProjectsDir), 0o755); err != nil {
		t.Fatal(err)
	}
	checksJSON := `"` + strings.Join(checks, `","`) + `"`
	cfg, err := config.Parse([]byte(`{"repos":[{"name":"` + sandboxtest.Repo + `","check":[` + checksJSON + `]}],"max_turns":120}`))
	if err != nil {
		t.Fatal(err)
	}
	m := sandboxtest.NewManager(t, f, sandboxtest.FakeEngine(t, body))
	srv := httptest.NewServer((&sandbox.Server{Manager: m, Token: "sandbox-secret", Logger: m.Logger}).Handler())
	t.Cleanup(srv.Close)
	gw, gh := newGateway(t), newHub(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := &Runner{
		Vault:   vaultfs.New(root),
		Config:  cfg,
		LiteLLM: &litellm.Client{BaseURL: gw.srv.URL, Key: "sk-master"},
		Sandbox: &sandboxclient.Client{BaseURL: srv.URL, Token: "sandbox-secret"},
		GitHub:  &github.App{ID: "4242", InstallationID: "77", Key: appKey(), BaseURL: gh.srv.URL},
		Work:    filepath.Join(t.TempDir(), "work"), GitEnv: f.Env, CloneHost: f.Host, PushHost: f.Host,
		PollInterval: 20 * time.Millisecond, Margin: 100 * time.Millisecond, TimeUnit: 50 * time.Millisecond, SpendWait: 0,
		Logger: logger,
	}
	return &rig{f: f, v: r.Vault, cfg: cfg, gw: gw, gh: gh, sbx: m, r: r}
}

func (rg *rig) approved(t *testing.T, slug string) {
	t.Helper()
	if err := rg.v.Create(slug, vaultfs.NewProject{Title: "Reader: Undo on a collapsed card", Request: "Add an Undo affordance after a card is collapsed.",
		Repo: sandboxtest.Repo, Base: "main", Model: "coding-best", Source: "form", BudgetUSD: 5, TimeLimitMin: 60}); err != nil {
		t.Fatal(err)
	}
	if err := rg.v.Transition(slug, vaultfs.StatusProposed, vaultfs.StatusApproved, map[string]string{"approved_at": "2026-12-07T10:00:00Z"}, "test"); err != nil {
		t.Fatal(err)
	}
}

func (rg *rig) project(t *testing.T, slug string) *vaultfs.Project {
	t.Helper()
	p, err := rg.v.Load(slug)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (rg *rig) file(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(rg.v.Root, rel))
	if err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	return string(b)
}

func TestRun_HappyPathEndsInReviewWithADraftPR(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"test -f NEW.txt"})
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusReview || p.FM["status"] != "active" {
		t.Fatalf("state = %s/%s", p.Status, p.FM["status"])
	}
	if p.FM["pr_number"] != "7" || !strings.Contains(p.FM["pr_url"], "/pull/7") || p.FM["commits"] != "1" || p.FM["files_changed"] != "1" ||
		p.FM["spend_usd"] != "0.0195" || p.FM["branch"] != "coder/reader-undo" || p.FM["started"] == "" || p.FM["finished"] == "" || p.FM["run_id"] == "" {
		t.Fatalf("front matter = %v", p.FM)
	}
	if p.SpendUSD != 0.0195 || p.Branch != "coder/reader-undo" {
		t.Errorf("parsed = spend %v branch %s", p.SpendUSD, p.Branch)
	}
	// The branch is on "GitHub", the pull request was opened as a draft.
	if got := strings.Join(rg.f.Branches(t), ","); got != "coder/reader-undo,main" {
		t.Errorf("branches = %s", got)
	}
	tokens, prs := rg.gh.snapshot()
	if tokens != 1 || len(prs) != 1 {
		t.Fatalf("github: %d tokens, %d prs", tokens, len(prs))
	}
	pr := prs[0]
	body, _ := pr["body"].(string)
	if pr["draft"] != true || pr["head"] != "coder/reader-undo" || pr["base"] != "main" || pr["title"] != "Reader: Undo on a collapsed card" ||
		!strings.Contains(body, "Added NEW.txt with a greeting.") || !strings.Contains(body, "`reader-undo`") || !strings.Contains(body, "1 checks passed") {
		t.Errorf("pr = %v", pr)
	}
	// The key: one, with the budget, the model (and the engine's small
	// model) and a life past the time limit; deleted.
	generated, deleted := rg.gw.snapshot()
	if len(generated) != 1 || generated[0]["max_budget"] != 5.0 || generated[0]["duration"] != "75m" {
		t.Fatalf("keys generated = %v", generated)
	}
	if models, _ := generated[0]["models"].([]any); len(models) != 2 || models[0] != "coding-best" || models[1] != "coding-fast" {
		t.Errorf("key models = %v", generated[0]["models"])
	}
	if len(deleted) != 1 || deleted[0] != "sk-run-x" {
		t.Errorf("keys deleted = %v", deleted)
	}
	// The sandbox's run is gone; the service's scratch is clean.
	if _, err := rg.r.Sandbox.Status(context.Background(), "reader-undo"); err == nil {
		t.Error("the sandbox run was not deleted")
	}
	if entries, _ := os.ReadDir(rg.r.Work); len(entries) != 0 {
		t.Errorf("work folder not clean: %v", entries)
	}
	// summary.md and the Log: metadata, the engine's summary where it belongs.
	summary := rg.file(t, "04_Projects/reader-undo/coding/summary.md")
	for _, want := range []string{"review · draft pull request #7", "Added NEW.txt with a greeting.", "NEW.txt", "1 checks passed", "gateway spend $0.0195", "(pushed)"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary lacks %q", want)
		}
	}
	master := rg.file(t, "04_Projects/reader-undo.md")
	for _, want := range []string{"coder: preparing", "coder: working · sandbox run started", "coder: pushing · 1 commits, 1 files", "coder: review · draft PR #7"} {
		if !strings.Contains(master, want) {
			t.Errorf("Log lacks %q", want)
		}
	}
	for _, never := range []string{"sk-run", "ghs_", "Added NEW.txt with a greeting."} {
		if strings.Contains(master, never) {
			t.Errorf("the project file carries %q", never)
		}
	}
}

func TestRun_FailingChecksBlockWithTheBranchPushed(t *testing.T) {
	rg := newRig(t, sandboxtest.OtherBody, []string{"test -f NEW.txt"})
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusBlocked || p.FM["blocked_reason"] != vaultfs.BlockedTests || p.FM["status"] != "paused" || p.FM["pr_url"] != "" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	if !strings.Contains(strings.Join(rg.f.Branches(t), ","), "coder/reader-undo") {
		t.Error("the branch was not pushed")
	}
	if _, prs := rg.gh.snapshot(); len(prs) != 0 {
		t.Error("a pull request was opened")
	}
	if !strings.Contains(rg.file(t, "04_Projects/reader-undo.md"), "blocked · tests: 1 of 1 checks failed") {
		t.Error("the Log does not say why")
	}
	if s := rg.file(t, "04_Projects/reader-undo/coding/summary.md"); !strings.Contains(s, "## Output of failed checks") {
		t.Error("summary lacks the failed check's output")
	}
}

func TestRun_DenyPathIsNotPushed(t *testing.T) {
	rg := newRig(t, sandboxtest.DenyBody, []string{"test -f NEW.txt"})
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusBlocked || p.FM["blocked_reason"] != vaultfs.BlockedUnsafe || p.FM["commits"] != "1" || p.FM["files_changed"] != "2" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	if got := strings.Join(rg.f.Branches(t), ","); got != "main" {
		t.Errorf("branches = %s; nothing may be pushed", got)
	}
	if tokens, _ := rg.gh.snapshot(); tokens != 0 {
		t.Error("a token was minted for nothing")
	}
	if !strings.Contains(rg.file(t, "04_Projects/reader-undo.md"), ".github/workflows/ci.yml (.github/**)") {
		t.Error("the Log does not name the file")
	}
}

// C3 (the loop): a run that changed nothing comes back with its answer
// like any other, in review; C1 blocked it as "nothing".
func TestRun_NothingCommittedComesBackWithTheAnswer(t *testing.T) {
	rg := newRig(t, sandboxtest.NothingBody, []string{"test -f README.md"})
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusReview || p.FM["blocked_reason"] != "" || p.FM["commits"] != "0" || p.FM["pr_number"] != "" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	if tokens, prs := rg.gh.snapshot(); tokens != 0 || len(prs) != 0 {
		t.Error("GitHub was asked for something with nothing to push")
	}
	if e := rg.thread(t, "reader-undo"); len(e) != 2 || e[1].Text != "Nothing to do: the feature exists." {
		t.Errorf("thread = %+v", e)
	}
	if got := strings.Join(rg.f.Branches(t), ","); got != "main" {
		t.Errorf("branches = %s", got)
	}
	if s := rg.file(t, "04_Projects/reader-undo/coding/summary.md"); !strings.Contains(s, "Nothing to do: the feature exists.") {
		t.Error("summary lacks the engine's words")
	}
}

func TestRun_BudgetRefusalBlocksBudget(t *testing.T) {
	rg := newRig(t, sandboxtest.BudgetBody, []string{"true"})
	rg.gw.spend = 0.0001
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusBlocked || p.FM["blocked_reason"] != vaultfs.BlockedBudget || p.FM["spend_usd"] != "0.0001" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	if _, deleted := rg.gw.snapshot(); len(deleted) != 1 {
		t.Error("the key was not deleted")
	}
}

func TestRun_TurnCapBlocksTurnsWithPartialWorkPushed(t *testing.T) {
	rg := newRig(t, sandboxtest.TurnsBody, []string{"test -f PART.txt"})
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusBlocked || p.FM["blocked_reason"] != vaultfs.BlockedTurns || p.FM["commits"] != "1" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	if !strings.Contains(strings.Join(rg.f.Branches(t), ","), "coder/reader-undo") {
		t.Error("partial work was not pushed")
	}
	if _, prs := rg.gh.snapshot(); len(prs) != 0 {
		t.Error("a pull request was opened for a capped run")
	}
}

func TestRun_TimeLimitIsEnforcedByTheService(t *testing.T) {
	rg := newRig(t, sandboxtest.SleepBody, []string{"true"})
	rg.approved(t, "reader-undo")
	// The project says 60 minutes; the config caps it at 1, which with the
	// test's clock is 50 ms, plus the 100 ms margin.
	rg.cfg.MaxTimeLimitMin = 1
	rg.sbx.TimeUnit = time.Second // the sandbox's own stop would come later; the service's comes first
	rg.gw.spend = nil             // never written: the engine's estimate (none) leaves it unknown
	started := time.Now()
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if time.Since(started) > 15*time.Second {
		t.Fatal("the run was not stopped in time")
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusBlocked || p.FM["blocked_reason"] != vaultfs.BlockedTime || p.FM["time_limit_min"] != "1" || p.FM["spend_usd"] != "0.0000" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
}

func TestRun_GatewayDownFails(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"true"})
	rg.gw.failGenerate = true
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusFailed || p.FM["status"] != "paused" || p.FM["finished"] == "" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	if !strings.Contains(rg.file(t, "04_Projects/reader-undo.md"), "failed · gateway key: gateway: POST /key/generate answered 500") {
		t.Error("the Log does not say what failed")
	}
	if rg.sbx.Running() != 0 {
		t.Error("a sandbox run was started without a key")
	}
}

func TestRun_PullRequestFailureLeavesTheBranch(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"test -f NEW.txt"})
	rg.gh.failPR = true
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusFailed {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	if !strings.Contains(strings.Join(rg.f.Branches(t), ","), "coder/reader-undo") {
		t.Error("the branch is not there")
	}
	master := rg.file(t, "04_Projects/reader-undo.md")
	if !strings.Contains(master, "pull request (the branch is pushed)") || !strings.Contains(master, "422") || strings.Contains(master, "ghs_") {
		t.Errorf("Log: %s", master)
	}
}

func TestRun_RefusesWhatIsNotApprovedOrAllowed(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"true"})
	if err := rg.v.Create("proposed-only", vaultfs.NewProject{Title: "T", Request: "Do a thing, please, in detail.", Repo: sandboxtest.Repo, Base: "main", Model: "m", Source: "form", BudgetUSD: 1, TimeLimitMin: 1}); err != nil {
		t.Fatal(err)
	}
	if err := rg.r.Run(context.Background(), "proposed-only"); err == nil {
		t.Error("a proposed project ran")
	}
	if err := rg.r.Run(context.Background(), "missing"); err == nil {
		t.Error("a missing project ran")
	}
	if p := rg.project(t, "proposed-only"); p.Status != vaultfs.StatusProposed {
		t.Errorf("state changed: %s", p.Status)
	}
	// A repository outside the allowlist: approved, then refused.
	if err := rg.v.Create("other-repo", vaultfs.NewProject{Title: "T", Request: "Do a thing, please, in detail.", Repo: "scheff-of-staff/other", Base: "main", Model: "m", Source: "file", BudgetUSD: 1, TimeLimitMin: 1}); err != nil {
		t.Fatal(err)
	}
	if err := rg.v.Transition("other-repo", vaultfs.StatusProposed, vaultfs.StatusApproved, nil, "test"); err != nil {
		t.Fatal(err)
	}
	if err := rg.r.Run(context.Background(), "other-repo"); err != nil {
		t.Fatal(err)
	}
	if p := rg.project(t, "other-repo"); p.Status != vaultfs.StatusFailed {
		t.Errorf("state = %s", p.Status)
	}
	if generated, _ := rg.gw.snapshot(); len(generated) != 0 {
		t.Error("a key was made for a refused run")
	}
}

func TestRun_BudgetAndTimeAreCappedByTheConfig(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"test -f NEW.txt"})
	rg.approved(t, "reader-undo")
	if err := rg.v.SetFields("reader-undo", map[string]string{"budget_usd": "50", "time_limit_min": "999"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusReview || p.FM["budget_usd"] != "10" || p.FM["time_limit_min"] != "120" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	generated, _ := rg.gw.snapshot()
	if generated[0]["max_budget"] != 10.0 || generated[0]["duration"] != "135m" {
		t.Errorf("key = %v", generated[0])
	}
}

func TestDecide(t *testing.T) {
	cfg, _ := config.Parse([]byte(`{"repos":[{"name":"o/r","check":["true"]}]}`))
	yes, no := true, false
	cases := []struct {
		name        string
		rec         *record
		final, why  string
		push, newPR bool
	}{
		{"done, nothing", &record{reason: "done", status: sandbox.Status{Bundle: &sandbox.Bundle{}}}, "review", "", false, false},
		{"budget, nothing", &record{reason: "budget", status: sandbox.Status{Bundle: &sandbox.Bundle{}}}, "blocked", "budget", false, false},
		{"error, nothing", &record{reason: "error", status: sandbox.Status{Bundle: &sandbox.Bundle{}}}, "blocked", "error", false, false},
		{"stopped, nothing", &record{reason: "stopped", status: sandbox.Status{Bundle: &sandbox.Bundle{}}}, "blocked", "stopped", false, false},
		{"done, checks passed", &record{reason: "done", status: sandbox.Status{ChecksPassed: &yes}, applied: applied(1, "a.go")}, "review", "", true, true},
		{"done, checks failed", &record{reason: "done", status: sandbox.Status{ChecksPassed: &no, Checks: []sandbox.Check{{Command: "x", ExitCode: 1}}}, applied: applied(1, "a.go")}, "blocked", "tests", true, false},
		{"done, no checks", &record{reason: "done", applied: applied(1, "a.go")}, "blocked", "tests", true, false},
		{"budget with work", &record{reason: "budget", status: sandbox.Status{ChecksPassed: &yes}, applied: applied(2, "a.go")}, "blocked", "budget", true, false},
		{"time with work", &record{reason: "time", applied: applied(2, "a.go")}, "blocked", "time", true, false},
		{"turns with work", &record{reason: "turns", applied: applied(2, "a.go")}, "blocked", "turns", true, false},
		{"deny path", &record{reason: "done", status: sandbox.Status{ChecksPassed: &yes}, applied: applied(1, ".github/x.yml")}, "blocked", "unsafe", false, false},
		{"too many files", &record{reason: "done", status: sandbox.Status{ChecksPassed: &yes}, applied: applied(1, many(201)...)}, "blocked", "unsafe", false, false},
		// The loop's outcomes (C3).
		{"question with work", &record{reason: "done", ending: "question", status: sandbox.Status{ChecksPassed: &no}, applied: applied(1, "a.go")}, "awaiting-input", "", true, false},
		{"question, nothing", &record{reason: "done", ending: "question", status: sandbox.Status{Bundle: &sandbox.Bundle{}}}, "awaiting-input", "", false, false},
		{"continue", &record{reason: "done", ending: "continue", remaining: 10, applied: applied(1, "a.go")}, "approved", "", true, false},
		{"continue, failing checks", &record{reason: "done", ending: "continue", remaining: 10, status: sandbox.Status{ChecksPassed: &no}, applied: applied(1, "a.go")}, "approved", "", true, false},
		{"continue, automatic runs used up", &record{reason: "done", ending: "continue", remaining: 10, autoRuns: 3, applied: applied(1, "a.go")}, "blocked", "auto", true, false},
		{"continue, thread spent", &record{reason: "done", ending: "continue", remaining: 0.05, applied: applied(1, "a.go")}, "blocked", "budget", true, false},
		{"continue, nothing", &record{reason: "done", ending: "continue", remaining: 10, status: sandbox.Status{Bundle: &sandbox.Bundle{}}}, "blocked", "auto", false, false},
		{"continue, deny path", &record{reason: "done", ending: "continue", remaining: 10, applied: applied(1, ".github/x.yml")}, "blocked", "unsafe", false, false},
		{"done said, checks passed", &record{reason: "done", ending: "done", status: sandbox.Status{ChecksPassed: &yes}, applied: applied(1, "a.go")}, "review", "", true, true},
		{"time ignores the ending", &record{reason: "time", ending: "continue", remaining: 10, applied: applied(1, "a.go")}, "blocked", "time", true, false},
	}
	for _, c := range cases {
		final, why, _, push, newPR := decide(c.rec, cfg)
		if final != c.final || why != c.why || push != c.push || newPR != c.newPR {
			t.Errorf("%s: %s/%s push %v pr %v; want %s/%s push %v pr %v", c.name, final, why, push, newPR, c.final, c.why, c.push, c.newPR)
		}
	}
}

func applied(commits int, files ...string) *bundle.Applied {
	return &bundle.Applied{Branch: "coder/x", Commits: commits, Files: files}
}

func many(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "f" + strings.Repeat("x", i%7) + ".go"
	}
	return out
}
