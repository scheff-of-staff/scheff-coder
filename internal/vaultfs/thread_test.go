package vaultfs

import (
	"errors"
	"strings"
	"testing"
)

func TestValidBlockedReason_TheLoopsReasons(t *testing.T) {
	for _, r := range []string{BlockedStopped, BlockedAuto} {
		if !ValidBlockedReason(r) {
			t.Errorf("%s is not a blocked reason", r)
		}
	}
	if BlockedStopped != "stopped" || BlockedAuto != "auto" {
		t.Error("the reasons' names are part of the front-matter contract")
	}
}

func TestCreate_WritesTheThreadBudgetAndLoadReadsTheThread(t *testing.T) {
	v := setup(t, nil)
	if err := v.Create("reader-tests", NewProject{Title: "Reader: tests", Request: "Add tests for the store, please.", Repo: "o/r", Base: "main",
		Model: "coding-best", Source: "form", BudgetUSD: 5, ThreadBudgetUSD: 25, TimeLimitMin: 60}); err != nil {
		t.Fatal(err)
	}
	if s := read(t, v, "04_Projects/reader-tests.md"); !strings.Contains(s, "\nthread_budget_usd: 25\n") {
		t.Fatalf("no thread budget in:\n%s", s)
	}
	if err := v.SetFields("reader-tests", map[string]string{"runs": "2", "auto_runs": "1"}, ""); err != nil {
		t.Fatal(err)
	}
	p, err := v.Load("reader-tests")
	if err != nil {
		t.Fatal(err)
	}
	if p.ThreadBudgetUSD != 25 || p.Runs != 2 || p.AutoRuns != 1 {
		t.Fatalf("thread = budget %v runs %d auto %d", p.ThreadBudgetUSD, p.Runs, p.AutoRuns)
	}
	// A C1 project has none of these: zero, and the runner applies defaults.
	old := setup(t, map[string]string{"reader.md": fixture})
	if p, err := old.Load("reader"); err != nil || p.ThreadBudgetUSD != 0 || p.Runs != 0 || p.AutoRuns != 0 {
		t.Fatalf("C1 project = %+v %v", p, err)
	}
}

func TestAppendCodingFile_CreatesWithTheHeaderThenAppends(t *testing.T) {
	v := setup(t, map[string]string{"reader.md": fixture})
	if err := v.AppendCodingFile("reader", "thread.md", "HEADER\n", "one\n"); err != nil {
		t.Fatal(err)
	}
	if err := v.AppendCodingFile("reader", "thread.md", "HEADER\n", "two\n"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, v, "04_Projects/reader/coding/thread.md"); got != "HEADER\none\ntwo\n" {
		t.Fatalf("thread.md = %q", got)
	}
	if err := v.AppendCodingFile("reader", "../../reader.md", "", "x"); err == nil {
		t.Error("appended outside the coding folder")
	}
	if err := v.AppendCodingFile("Bad Slug", "thread.md", "", "x"); err == nil {
		t.Error("appended for a bad slug")
	}
	if !strings.HasPrefix(read(t, v, "04_Projects/reader.md"), "---\ntype: project") {
		t.Error("the master file was touched")
	}
}

func TestReply_AppendsAndQueuesOnlyOnTheOperatorsTurn(t *testing.T) {
	review := strings.Replace(fixture, "coding_status: proposed", "coding_status: review", 1)
	v := setup(t, map[string]string{"reader.md": review, "busy.md": strings.Replace(fixture, "coding_status: proposed", "coding_status: working", 1)})
	from, err := v.Reply("reader", "HEADER\n", "ENTRY\n", map[string]string{"auto_runs": "0"}, "reply · dashboard")
	if err != nil || from != StatusReview {
		t.Fatalf("reply: %q %v", from, err)
	}
	p, _ := v.Load("reader")
	if p.Status != StatusApproved || p.FM["status"] != "active" || p.FM["auto_runs"] != "0" {
		t.Fatalf("after reply: %s %v", p.Status, p.FM)
	}
	if got := read(t, v, "04_Projects/reader/coding/thread.md"); got != "HEADER\nENTRY\n" {
		t.Fatalf("thread.md = %q", got)
	}
	if !strings.Contains(read(t, v, "04_Projects/reader.md"), "— coder: approved · reply · dashboard\n") {
		t.Error("no Log bullet")
	}
	// Not the operator's turn: nothing is written.
	for _, slug := range []string{"reader", "busy"} {
		if _, err := v.Reply(slug, "HEADER\n", "AGAIN\n", nil, "reply"); !errors.Is(err, ErrState) {
			t.Errorf("%s: err = %v, want ErrState", slug, err)
		}
	}
	if got := read(t, v, "04_Projects/reader/coding/thread.md"); strings.Contains(got, "AGAIN") {
		t.Error("a refused reply reached the thread")
	}
}

func TestSetRequest_OnlyWhileProposed(t *testing.T) {
	v := setup(t, map[string]string{"reader.md": fixture, "queued.md": strings.Replace(fixture, "coding_status: proposed", "coding_status: approved", 1)})
	if err := v.SetRequest("reader", "Add Undo, and a test for it.\n\n### Notes\n\nKeep the shortcuts."); err != nil {
		t.Fatal(err)
	}
	p, _ := v.Load("reader")
	if p.Request != "Add Undo, and a test for it.\n\n### Notes\n\nKeep the shortcuts." || p.Status != StatusProposed {
		t.Fatalf("request = %q (%s)", p.Request, p.Status)
	}
	s := read(t, v, "04_Projects/reader.md")
	if !strings.Contains(s, "— coder: proposed · file\n") || !strings.Contains(s, "— coder: request edited\n") || strings.Contains(s, "Keep the existing keyboard shortcuts.") {
		t.Fatalf("file:\n%s", s)
	}
	if err := v.SetRequest("queued", "Something else entirely, please."); !errors.Is(err, ErrState) {
		t.Errorf("an approved request was edited: %v", err)
	}
}
