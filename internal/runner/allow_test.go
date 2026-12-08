package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
)

func TestRun_TheRepositorysAllowListReachesTheEngine(t *testing.T) {
	out := t.TempDir()
	body := `cp "$HOME/args.txt" "` + out + `/args.txt"` + "\n" + sandboxtest.HappyBody
	rg := newRig(t, body, []string{"test -f NEW.txt"})
	cfg, err := config.Parse([]byte(`{"repos":[{"name":"` + sandboxtest.Repo + `","check":["test -f NEW.txt"],"allow":["go test","go build"]}],"max_turns":120}`))
	if err != nil {
		t.Fatal(err)
	}
	rg.r.Config = cfg
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(out, "args.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Bash(go test *)", "Bash(go build *)", "Bash(test -f NEW.txt)"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the engine's allowlist lacks %q", want)
		}
	}
	if p := rg.project(t, "reader-undo"); p.Status != "review" {
		t.Fatalf("status = %s", p.Status)
	}
}
