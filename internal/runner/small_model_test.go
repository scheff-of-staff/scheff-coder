package runner

import (
	"context"
	"testing"
)

// A run's key allows the task's model and the engine's small model, which
// the engine calls for its own housekeeping; nothing else.

func generatedKeyModels(t *testing.T, rg *rig) []any {
	t.Helper()
	generated, _ := rg.gw.snapshot()
	if len(generated) != 1 {
		t.Fatalf("keys generated = %v", generated)
	}
	models, _ := generated[0]["models"].([]any)
	return models
}

func TestRun_TheKeyAllowsTheEnginesSmallModel(t *testing.T) {
	keep := t.TempDir()
	rg := modelsRig(t, endingBody(keep, true, `Done.\nOutcome: done`))
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if m := generatedKeyModels(t, rg); len(m) != 2 || m[0] != "coding-best" || m[1] != "coding-fast" {
		t.Errorf("key models = %v", m)
	}
}

func TestRun_ATaskOnTheSmallModelHasItOnce(t *testing.T) {
	keep := t.TempDir()
	rg := modelsRig(t, endingBody(keep, true, `Done.\nOutcome: done`))
	rg.approved(t, "reader-undo")
	if err := rg.v.SetFields("reader-undo", map[string]string{"model": "coding-fast"}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if m := generatedKeyModels(t, rg); len(m) != 1 || m[0] != "coding-fast" {
		t.Errorf("key models = %v", m)
	}
}
