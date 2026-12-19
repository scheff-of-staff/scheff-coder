package runner

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
)

func TestProjectGuide_ReadsTheBaseWithAReadToken(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"true"})
	if text, found, err := rg.r.ProjectGuide(context.Background(), sandboxtest.Repo, "main"); err != nil || found || text != "" {
		t.Fatalf("absent: %q %v %v", text, found, err)
	}
	fixtureGuide(t, rg, "PROJECT\n")
	text, found, err := rg.r.ProjectGuide(context.Background(), sandboxtest.Repo, "main")
	if err != nil || !found || text != "PROJECT\n" {
		t.Fatalf("guide: %q %v %v", text, found, err)
	}
	reads, perms := rg.gh.readSnapshot()
	if reads != 2 || perms[0]["contents"] != "read" {
		t.Errorf("read tokens = %d %v", reads, perms)
	}
	if tokens, _ := rg.gh.snapshot(); tokens != 0 {
		t.Errorf("write tokens = %d", tokens)
	}
	if entries, _ := os.ReadDir(rg.r.Work); len(entries) != 0 {
		t.Errorf("left in the scratch folder: %v", entries)
	}
	if _, _, err := rg.r.ProjectGuide(context.Background(), "someone/else", "main"); err == nil {
		t.Error("read a repository off the allowlist")
	}
	fixtureGuide(t, rg, strings.Repeat("x", sandbox.MaxGuide+1))
	if _, _, err := rg.r.ProjectGuide(context.Background(), sandboxtest.Repo, "main"); err == nil {
		t.Error("over the cap read")
	}
}
