package vaultfs

import (
	"errors"
	"strings"
	"testing"
)

// A task's model and effort live in its project file. The operator can
// change them before approval and on their turn, never while a run is on.

func TestLoad_ReadsTheEffort(t *testing.T) {
	v := setup(t, map[string]string{"a.md": strings.Replace(fixture, "model: coding-best", "model: coding-fast\neffort: high", 1)})
	p, err := v.Load("a")
	if err != nil {
		t.Fatal(err)
	}
	if p.Model != "coding-fast" || p.Effort != "high" {
		t.Fatalf("model %q effort %q", p.Model, p.Effort)
	}
}

func TestCreate_WritesTheEffortOnlyWhenSet(t *testing.T) {
	v := setup(t, nil)
	np := NewProject{Title: "T", Request: "A brief long enough.", Repo: "o/r", Base: "main", Model: "coding-best", BudgetUSD: 5, TimeLimitMin: 60}
	if err := v.Create("plain", np); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(read(t, v, "04_Projects/plain.md"), "effort:") {
		t.Error("a task without an effort got one")
	}
	np.Effort = "medium"
	if err := v.Create("tuned", np); err != nil {
		t.Fatal(err)
	}
	if p, _ := v.Load("tuned"); p.Effort != "medium" {
		t.Errorf("effort = %q", p.Effort)
	}
}

func TestSetRunSettings_OnlyBeforeApprovalAndOnTheOperatorsTurn(t *testing.T) {
	review := strings.Replace(fixture, "coding_status: proposed", "coding_status: review", 1)
	working := strings.Replace(fixture, "coding_status: proposed", "coding_status: working", 1)
	v := setup(t, map[string]string{"p.md": fixture, "r.md": review, "w.md": working})

	if err := v.SetRunSettings("p", "coding-fast", "high"); err != nil {
		t.Fatal(err)
	}
	p, _ := v.Load("p")
	if p.Model != "coding-fast" || p.Effort != "high" || p.Status != StatusProposed {
		t.Fatalf("proposed: model %q effort %q status %s", p.Model, p.Effort, p.Status)
	}
	if !strings.Contains(read(t, v, "04_Projects/p.md"), "— coder: run settings · model coding-fast, effort high\n") {
		t.Errorf("Log:\n%s", read(t, v, "04_Projects/p.md"))
	}
	// Back to the engine's default effort.
	if err := v.SetRunSettings("p", "coding-fast", ""); err != nil {
		t.Fatal(err)
	}
	if p, _ := v.Load("p"); p.Effort != "" {
		t.Fatalf("effort = %q", p.Effort)
	}
	if !strings.Contains(read(t, v, "04_Projects/p.md"), "— coder: run settings · model coding-fast, effort default\n") {
		t.Errorf("Log:\n%s", read(t, v, "04_Projects/p.md"))
	}

	if err := v.SetRunSettings("r", "coding-fast", "low"); err != nil {
		t.Fatalf("on the operator's turn: %v", err)
	}
	if p, _ := v.Load("r"); p.Status != StatusReview || p.Model != "coding-fast" || p.Effort != "low" {
		t.Fatalf("review: %s %q %q", p.Status, p.Model, p.Effort)
	}

	before := read(t, v, "04_Projects/w.md")
	if err := v.SetRunSettings("w", "coding-fast", "low"); !errors.Is(err, ErrState) {
		t.Fatalf("while working: %v", err)
	}
	if read(t, v, "04_Projects/w.md") != before {
		t.Error("a refused change was written")
	}
}
