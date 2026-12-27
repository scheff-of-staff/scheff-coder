package runner

import (
	"context"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// A task that chose an effort has it on the run's key, so the spend log
// can be read by effort as well as by model.

func TestRun_LabelsTheKeyWithTheTasksEffort(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"test -f NEW.txt"})
	if err := rg.v.Create("reader-undo", vaultfs.NewProject{Title: "Reader: Undo on a collapsed card", Request: "Add an Undo affordance after a card is collapsed.",
		Repo: sandboxtest.Repo, Base: "main", Model: "coding-best", Effort: "high", Source: "form", BudgetUSD: 5, TimeLimitMin: 60}); err != nil {
		t.Fatal(err)
	}
	if err := rg.v.Transition("reader-undo", vaultfs.StatusProposed, vaultfs.StatusApproved, map[string]string{"approved_at": "2026-12-07T10:00:00Z"}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	generated, _ := rg.gw.snapshot()
	if len(generated) != 1 {
		t.Fatalf("keys generated = %d", len(generated))
	}
	meta, _ := generated[0]["metadata"].(map[string]any)
	raw, _ := meta["tags"].([]any)
	tags := make([]string, 0, len(raw))
	for _, v := range raw {
		tags = append(tags, v.(string))
	}
	if got := strings.Join(tags, ","); got != "service:coder,kind:coding,project:reader-undo,stage:engine,effort:high" {
		t.Errorf("key tags = %q", got)
	}
}
