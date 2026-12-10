package runner

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// The service fetches the repository with a read-only token and hands it
// to the sandbox as a bundle, so a private repository works and no GitHub
// credential enters the sandbox. Its clone before the push reads the same
// way; only the push gets a token that can write.
func TestRun_TheServiceFetchesTheSourceWithAReadToken(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"test -f NEW.txt"})
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if p := rg.project(t, "reader-undo"); p.Status != vaultfs.StatusReview || p.FM["pr_number"] != "7" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	reads, perms := rg.gh.readSnapshot()
	if reads != 2 {
		t.Errorf("read tokens = %d, want 2: the sandbox's source and the clone the bundle is applied to", reads)
	}
	for _, p := range perms {
		if p["contents"] != "read" || p["metadata"] != "read" || len(p) != 2 {
			t.Errorf("a read token asked for %v", p)
		}
	}
	if tokens, _ := rg.gh.snapshot(); tokens != 1 {
		t.Errorf("write tokens = %d, want 1 (the push)", tokens)
	}
	if entries, _ := os.ReadDir(rg.r.Work); len(entries) != 0 {
		t.Errorf("left in the service's scratch folder: %v", entries)
	}
	if _, err := os.Stat(rg.sbx.Work.SourcePath("reader-undo")); !os.IsNotExist(err) {
		t.Error("the source is still in the sandbox")
	}
}

func TestRun_AFailedFetchFailsBeforeAKeyIsMade(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"true"})
	rg.r.CloneHost = "file:///nowhere"
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if p := rg.project(t, "reader-undo"); p.Status != vaultfs.StatusFailed {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	if !strings.Contains(rg.file(t, "04_Projects/reader-undo.md"), "failed · fetch main:") {
		t.Error("the Log does not say the fetch failed")
	}
	if generated, _ := rg.gw.snapshot(); len(generated) != 0 {
		t.Error("a gateway key was made for a run that could not start")
	}
	if rg.sbx.Running() != 0 {
		t.Error("a sandbox run was started")
	}
}

// A run that fails after its source was uploaded leaves nothing in the
// sandbox.
func TestRun_AFailureAfterTheUploadLeavesNoSource(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"true"})
	rg.gw.failGenerate = true
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if p := rg.project(t, "reader-undo"); p.Status != vaultfs.StatusFailed {
		t.Fatalf("project = %s", p.Status)
	}
	if _, err := os.Stat(rg.sbx.Work.SourcePath("reader-undo")); !os.IsNotExist(err) {
		t.Error("the source was left in the sandbox")
	}
}
