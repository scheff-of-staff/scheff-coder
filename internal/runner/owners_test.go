package runner

import (
	"context"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// One App, installed on each owner: a run takes its tokens from its
// repository's owner's installation.
func TestRun_TheOwnersInstallationServesTheRun(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"test -f NEW.txt"})
	rg.r.GitHub.InstallationID = ""
	rg.r.GitHub.Installations = map[string]string{"scheff-of-staff": "77"}
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if p := rg.project(t, "reader-undo"); p.Status != vaultfs.StatusReview || p.FM["pr_number"] != "7" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
}

func TestRun_AnOwnerWithoutAnInstallationFailsBeforeAKey(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"true"})
	rg.r.GitHub.InstallationID = ""
	rg.r.GitHub.Installations = map[string]string{"example-org": "88"}
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	if p := rg.project(t, "reader-undo"); p.Status != vaultfs.StatusFailed {
		t.Fatalf("project = %s", p.Status)
	}
	if log := rg.file(t, "04_Projects/reader-undo.md"); !strings.Contains(log, "no installation for scheff-of-staff") {
		t.Error("the Log does not name the owner")
	}
	if generated, _ := rg.gw.snapshot(); len(generated) != 0 {
		t.Error("a gateway key was made")
	}
}

// Where the repository has no draft pull requests, the thread's pull
// request opens as an ordinary one, and the project says so.
func TestRun_ThePullRequestOpensPlainWhereDraftsArentAvailable(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"test -f NEW.txt"})
	rg.gh.noDrafts = true
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	p := rg.project(t, "reader-undo")
	if p.Status != vaultfs.StatusReview || p.FM["pr_number"] != "7" || p.FM["pr_draft"] != "false" {
		t.Fatalf("project = %s %v", p.Status, p.FM)
	}
	if _, prs := rg.gh.snapshot(); len(prs) != 1 || prs[0]["draft"] != false {
		t.Fatalf("prs = %v", prs)
	}
	doc := rg.file(t, "04_Projects/reader-undo.md")
	if !strings.Contains(doc, "PR #7, not a draft") {
		t.Error("the Log does not say the pull request isn't a draft")
	}
	if s := rg.file(t, "04_Projects/reader-undo/coding/summary.md"); !strings.Contains(s, "review · pull request #7") || strings.Contains(s, "draft pull request #7") {
		t.Error("the summary calls it a draft")
	}
}
