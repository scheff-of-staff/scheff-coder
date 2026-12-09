package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
	"github.com/scheff-of-staff/scheff-coder/internal/thread"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

var workingFixture = strings.Replace(strings.Replace(hubFixture, "coding_status: review", "coding_status: working", 1), "# Hub: tidy", "# Hub: busy", 1)

// withHooks is newHarness with the runner's hooks: Stop records the slug
// and answers err; Live answers st.
func withHooks(t *testing.T, files map[string]string, stopErr error, st sandbox.Status) (*harness, *[]string) {
	t.Helper()
	h := newHarness(t, files)
	stopped := &[]string{}
	h.svc.Stop = func(_ context.Context, slug string) error { *stopped = append(*stopped, slug); return stopErr }
	h.svc.Live = func(context.Context, string) (sandbox.Status, error) { return st, nil }
	h.reregister()
	return h, stopped
}

func readFile(t *testing.T, h *harness, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.vault.Root, rel))
	if err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	return string(b)
}

func TestReply_QueuesTheNextRunWithTheMessageInTheThread(t *testing.T) {
	h := newHarness(t, map[string]string{"hub": hubFixture})
	rec, out := h.do("POST", "/reply", "dash-token", map[string]any{"slug": "hub", "message": "Keep the old name, and add a test for it."})
	if rec.Code != 200 || out["coding_status"] != "approved" || out["queued"] != true {
		t.Fatalf("reply: %d %v", rec.Code, out)
	}
	if strings.Join(h.queued, ",") != "hub" {
		t.Fatalf("queued %v", h.queued)
	}
	p, _ := h.vault.Load("hub")
	if p.Status != vaultfs.StatusApproved || p.FM["auto_runs"] != "0" || p.FM["replied_at"] != "2026-12-07T12:00:00Z" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	// The thread starts with the brief when no run wrote it yet.
	e := thread.Parse(readFile(t, h, "04_Projects/hub/coding/thread.md"))
	if len(e) != 2 || !e[0].Brief || e[0].Text != "Tidy the Makefile help text, keeping every target." ||
		e[1].Who != thread.Operator || e[1].Text != "Keep the old name, and add a test for it." {
		t.Fatalf("thread = %+v", e)
	}
	master := readFile(t, h, "04_Projects/hub.md")
	if !strings.Contains(master, "— coder: approved · reply from review\n") || strings.Contains(master, "Keep the old name") {
		t.Errorf("Log:\n%s", master)
	}
	// Not the operator's turn any more.
	if rec, _ := h.do("POST", "/reply", "dash-token", map[string]any{"slug": "hub", "message": "And another thing."}); rec.Code != 409 {
		t.Errorf("a second reply: %d", rec.Code)
	}
	if n := len(thread.Parse(readFile(t, h, "04_Projects/hub/coding/thread.md"))); n != 2 {
		t.Errorf("the refused reply reached the thread (%d entries)", n)
	}
}

func TestReply_CanRaiseTheThreadsBudget(t *testing.T) {
	h := newHarness(t, map[string]string{"hub": hubFixture})
	rec, _ := h.do("POST", "/reply", "dash-token", map[string]any{"slug": "hub", "message": "Go on.", "thread_budget_usd": 35})
	if rec.Code != 200 {
		t.Fatalf("reply: %d", rec.Code)
	}
	if p, _ := h.vault.Load("hub"); p.ThreadBudgetUSD != 35 {
		t.Fatalf("thread budget = %v", p.ThreadBudgetUSD)
	}
}

func TestReply_OnASpentThreadAsksForMoreMoney(t *testing.T) {
	spent := strings.Replace(hubFixture, "spend_usd: 0.42", "spend_usd: 19.95", 1)
	h := newHarness(t, map[string]string{"hub": spent})
	rec, out := h.do("POST", "/reply", "dash-token", map[string]any{"slug": "hub", "message": "Go on."})
	if rec.Code != 400 || !strings.Contains(out["error"].(string), "thread_budget_usd") {
		t.Fatalf("a reply to a spent thread: %d %v", rec.Code, out)
	}
	if _, err := h.vault.ReadCodingFile("hub", "thread.md"); err == nil {
		t.Error("the refused reply reached the thread")
	}
	if rec, _ := h.do("POST", "/reply", "dash-token", map[string]any{"slug": "hub", "message": "Go on.", "thread_budget_usd": 30}); rec.Code != 200 {
		t.Fatalf("with more money: %d", rec.Code)
	}
}

func TestReply_Refuses(t *testing.T) {
	h := newHarness(t, map[string]string{"hub": hubFixture, "reader": readerFixture, "busy": workingFixture})
	for name, c := range map[string]struct {
		body any
		code int
	}{
		"proposed":            {map[string]any{"slug": "reader", "message": "Go."}, 409},
		"working":             {map[string]any{"slug": "busy", "message": "Go."}, 409},
		"missing":             {map[string]any{"slug": "nope", "message": "Go."}, 404},
		"bad slug":            {map[string]any{"slug": "../hub", "message": "Go."}, 400},
		"empty":               {map[string]any{"slug": "hub", "message": "  "}, 400},
		"too long":            {map[string]any{"slug": "hub", "message": strings.Repeat("x", 4001)}, 400},
		"nul":                 {map[string]any{"slug": "hub", "message": "a\x00b"}, 400},
		"unknown key":         {map[string]any{"slug": "hub", "message": "Go.", "mode": "plan"}, 400},
		"budget over ceiling": {map[string]any{"slug": "hub", "message": "Go.", "thread_budget_usd": 51}, 400},
		"budget under spend":  {map[string]any{"slug": "hub", "message": "Go.", "thread_budget_usd": 0.3}, 400},
		"not json":            {"{", 400},
	} {
		if rec, out := h.do("POST", "/reply", "dash-token", c.body); rec.Code != c.code {
			t.Errorf("%s: %d %v (want %d)", name, rec.Code, out, c.code)
		}
	}
	if rec, _ := h.do("POST", "/reply", "", map[string]any{"slug": "hub", "message": "Go."}); rec.Code != 401 {
		t.Errorf("no token: %d", rec.Code)
	}
	if len(h.queued) != 0 {
		t.Fatalf("refusals queued %v", h.queued)
	}
}

func TestClose_EndsTheThreadOnTheOperatorsTurn(t *testing.T) {
	h := newHarness(t, map[string]string{"hub": hubFixture, "reader": readerFixture, "busy": workingFixture})
	for _, slug := range []string{"hub", "reader"} {
		rec, out := h.do("POST", "/close", "dash-token", map[string]any{"slug": slug})
		if rec.Code != 200 || out["coding_status"] != "done" {
			t.Fatalf("close %s: %d %v", slug, rec.Code, out)
		}
		if p, _ := h.vault.Load(slug); p.Status != vaultfs.StatusDone || p.FM["status"] != "done" {
			t.Fatalf("%s = %s", slug, p.Status)
		}
	}
	if !strings.Contains(readFile(t, h, "04_Projects/hub.md"), "— coder: done · closed\n") {
		t.Error("no Log bullet")
	}
	for name, c := range map[string]struct {
		slug string
		code int
	}{"working": {"busy", 409}, "done": {"hub", 409}, "missing": {"nope", 404}} {
		if rec, _ := h.do("POST", "/close", "dash-token", map[string]any{"slug": c.slug}); rec.Code != c.code {
			t.Errorf("%s: %d (want %d)", name, rec.Code, c.code)
		}
	}
}

func TestStop_AsksTheSandboxForAWorkingRunOnly(t *testing.T) {
	h, stopped := withHooks(t, map[string]string{"hub": hubFixture, "busy": workingFixture}, nil, sandbox.Status{})
	if rec, out := h.do("POST", "/stop", "dash-token", map[string]any{"slug": "busy"}); rec.Code != 202 || out["stopping"] != true {
		t.Fatalf("stop: %d %v", rec.Code, out)
	}
	if rec, _ := h.do("POST", "/stop", "dash-token", map[string]any{"slug": "hub"}); rec.Code != 409 {
		t.Errorf("a run in review was stopped: %d", rec.Code)
	}
	if strings.Join(*stopped, ",") != "busy" {
		t.Errorf("stopped %v", *stopped)
	}
	// The sandbox has no such run (still starting, or finishing).
	h2, _ := withHooks(t, map[string]string{"busy": workingFixture}, errors.New("no such run"), sandbox.Status{})
	if rec, _ := h2.do("POST", "/stop", "dash-token", map[string]any{"slug": "busy"}); rec.Code != 409 {
		t.Errorf("a sandbox refusal: %d", rec.Code)
	}
	// Runs are off: there is nothing to stop.
	h3 := newHarness(t, map[string]string{"busy": workingFixture})
	if rec, _ := h3.do("POST", "/stop", "dash-token", map[string]any{"slug": "busy"}); rec.Code != 503 {
		t.Errorf("runs off: %d", rec.Code)
	}
}

func TestRequest_ReplacesTheBriefWhileProposed(t *testing.T) {
	h := newHarness(t, map[string]string{"reader": readerFixture, "hub": hubFixture})
	brief := "Add an Undo affordance after a card is collapsed, with a test."
	if rec, out := h.do("POST", "/request", "dash-token", map[string]any{"slug": "reader", "prompt": brief}); rec.Code != 200 {
		t.Fatalf("request: %d %v", rec.Code, out)
	}
	if p, _ := h.vault.Load("reader"); p.Request != brief || p.Status != vaultfs.StatusProposed {
		t.Fatalf("project = %q %s", p.Request, p.Status)
	}
	for name, c := range map[string]struct {
		body any
		code int
	}{
		"review":    {map[string]any{"slug": "hub", "prompt": brief}, 409},
		"too short": {map[string]any{"slug": "reader", "prompt": "Undo."}, 400},
		"log line":  {map[string]any{"slug": "reader", "prompt": brief + "\n## Log\n"}, 400},
		"missing":   {map[string]any{"slug": "nope", "prompt": brief}, 404},
	} {
		if rec, _ := h.do("POST", "/request", "dash-token", c.body); rec.Code != c.code {
			t.Errorf("%s: %d (want %d)", name, rec.Code, c.code)
		}
	}
}

func TestTask_OneWithItsBriefThreadAndLiveRun(t *testing.T) {
	st := sandbox.Status{State: sandbox.StateWorking, ElapsedMs: 61000, Engine: &sandbox.Summary{Events: map[string]int{"assistant": 7},
		Tools: map[string]int{"Edit": 3, "Bash": 4}, DeniedEvents: 1, FinalText: "never shown"}}
	h, _ := withHooks(t, map[string]string{"hub": hubFixture, "busy": workingFixture}, nil, st)
	entries := thread.Entry{At: time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC), Who: thread.Operator, Brief: true, Text: "Tidy the Makefile help text, keeping every target."}.Markdown() +
		thread.Entry{At: time.Date(2026, 12, 7, 11, 30, 0, 0, time.UTC), Who: thread.Agent, RunID: "r1", Outcome: "done", Meta: "3 commits", Text: "Tidied."}.Markdown()
	if err := h.vault.AppendCodingFile("hub", "thread.md", thread.Header("hub", "Hub: tidy"), entries); err != nil {
		t.Fatal(err)
	}
	rec, out := h.do("GET", "/tasks/hub", "dash-token", nil)
	if rec.Code != 200 || out["request"] != "Tidy the Makefile help text, keeping every target." || out["your_turn"] != true || out["live"] != nil {
		t.Fatalf("task: %d %v", rec.Code, out)
	}
	task, _ := out["task"].(map[string]any)
	if task["coding_status"] != "review" || task["pr_number"] != "99" || task["thread_budget_usd"] != 20.0 {
		t.Errorf("task = %v", task)
	}
	th, _ := out["thread"].([]any)
	if len(th) != 2 {
		t.Fatalf("thread = %v", out["thread"])
	}
	last, _ := th[1].(map[string]any)
	if last["who"] != "agent" || last["outcome"] != "done" || last["meta"] != "3 commits" || last["text"] != "Tidied." || last["run_id"] != "r1" {
		t.Errorf("entry = %v", last)
	}
	// A working run: its live numbers, never its words.
	rec, out = h.do("GET", "/tasks/busy", "dash-token", nil)
	live, _ := out["live"].(map[string]any)
	if rec.Code != 200 || live == nil || live["state"] != "working" || live["turns"] != 7.0 || live["tool_calls"] != 7.0 || live["denied"] != 1.0 || live["elapsed_ms"] != 61000.0 {
		t.Fatalf("live: %d %v", rec.Code, out["live"])
	}
	if strings.Contains(rec.Body.String(), "never shown") {
		t.Error("the live view carries the engine's words")
	}
	if out["thread"] == nil {
		t.Error("a task with no thread file should answer an empty thread")
	}
	if rec, _ := h.do("GET", "/tasks/nope", "dash-token", nil); rec.Code != 404 {
		t.Errorf("missing: %d", rec.Code)
	}
	if rec, _ := h.do("GET", "/tasks/hub", "", nil); rec.Code != 401 {
		t.Errorf("no token: %d", rec.Code)
	}
}

func TestPropose_TakesAThreadBudget(t *testing.T) {
	h := newHarness(t, nil)
	rec, out := h.do("POST", "/propose", "dash-token", map[string]any{"title": "Reader: tests", "repo": "scheff-of-staff/scheff-reader",
		"prompt": "Add tests for the store, please.", "thread_budget_usd": 30})
	if rec.Code != 201 || out["thread_budget_usd"] != 30.0 {
		t.Fatalf("propose: %d %v", rec.Code, out)
	}
	if p, _ := h.vault.Load("reader-tests"); p.ThreadBudgetUSD != 30 {
		t.Fatalf("thread budget = %v", p.ThreadBudgetUSD)
	}
}
