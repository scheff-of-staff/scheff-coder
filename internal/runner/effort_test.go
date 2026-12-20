package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// A run uses its task's model and effort: the key is bound to that model,
// the engine is started with it and with the effort, and the answer's
// entry in the thread names both.

func modelsRig(t *testing.T, body string) *rig {
	t.Helper()
	rg := newRig(t, body, []string{"true"})
	cfg, err := config.Parse([]byte(`{"repos":[{"name":"` + sandboxtest.Repo + `","check":["true"]}],"max_turns":120,"models":["coding-best","coding-fast"]}`))
	if err != nil {
		t.Fatal(err)
	}
	rg.cfg, rg.r.Config = cfg, cfg
	return rg
}

func TestRun_UsesTheTasksModelAndEffort(t *testing.T) {
	keep := t.TempDir()
	body := `printf '%s|%s\n' "$CLAUDE_CODE_EFFORT_LEVEL" "$CLAUDE_CODE_ALWAYS_ENABLE_EFFORT" > ` + keep + `/effort.txt
` + endingBody(keep, true, `Done.\nOutcome: done`)
	rg := modelsRig(t, body)
	rg.approved(t, "reader-undo")
	if err := rg.v.SetFields("reader-undo", map[string]string{"model": "coding-fast", "effort": "high"}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	generated, _ := rg.gw.snapshot()
	if models, _ := generated[0]["models"].([]any); len(models) != 1 || models[0] != "coding-fast" {
		t.Errorf("key models = %v", generated[0]["models"])
	}
	args := argsKept(t, keep)
	if len(args) != 1 || !strings.Contains(args[0], "--model\ncoding-fast\n") {
		t.Errorf("engine args = %v", args)
	}
	if b, _ := os.ReadFile(filepath.Join(keep, "effort.txt")); string(b) != "high|1\n" {
		t.Errorf("engine effort env = %q", b)
	}
	e := rg.thread(t, "reader-undo")
	if meta := e[len(e)-1].Meta; !strings.HasSuffix(meta, " · coding-fast · effort high") {
		t.Errorf("entry meta = %q", meta)
	}
}

func TestRun_TheDefaultEffortSendsNothing(t *testing.T) {
	keep := t.TempDir()
	body := `printf '%s|%s\n' "$CLAUDE_CODE_EFFORT_LEVEL" "$CLAUDE_CODE_ALWAYS_ENABLE_EFFORT" > ` + keep + `/effort.txt
` + endingBody(keep, true, `Done.\nOutcome: done`)
	rg := modelsRig(t, body)
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(keep, "effort.txt")); string(b) != "|\n" {
		t.Errorf("engine effort env = %q", b)
	}
	e := rg.thread(t, "reader-undo")
	if meta := e[len(e)-1].Meta; !strings.HasSuffix(meta, " · coding-best · effort default") {
		t.Errorf("entry meta = %q", meta)
	}
}

func TestRun_AModelOffTheListFailsBeforeAnythingStarts(t *testing.T) {
	rg := modelsRig(t, sandboxtest.HappyBody)
	rg.approved(t, "reader-undo")
	if err := rg.v.SetFields("reader-undo", map[string]string{"model": "coding-gone"}, "test"); err != nil {
		t.Fatal(err)
	}
	_ = rg.r.Run(context.Background(), "reader-undo")
	if p := rg.project(t, "reader-undo"); p.Status != vaultfs.StatusFailed {
		t.Fatalf("state = %s", p.Status)
	}
	if generated, _ := rg.gw.snapshot(); len(generated) != 0 {
		t.Error("a key was made for a model off the list")
	}
	if !strings.Contains(rg.file(t, "04_Projects/reader-undo.md"), "model is not on the coder's list") {
		t.Error("the Log does not say why")
	}
}
