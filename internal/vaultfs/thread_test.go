package vaultfs

import (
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
