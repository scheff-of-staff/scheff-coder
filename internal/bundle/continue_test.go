package bundle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
)

// pushedRun is a thread's first run, applied and pushed: coder/<slug> on
// the fixture's remote with one commit. It returns the branch's tip.
func pushedRun(t *testing.T, f *sandboxtest.Fixture, slug string) string {
	t.Helper()
	_, b := sandboxWork(t, f, slug, map[string]string{"run1.go": "package one\n"})
	a, err := Apply(context.Background(), Opts{Dir: filepath.Join(t.TempDir(), "svc"), CloneURL: f.CloneURL(), Base: "main", Branch: "coder/" + slug, Bundle: b, Env: f.Env})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Push(context.Background(), f.Bare, ""); err != nil {
		t.Fatal(err)
	}
	return a.Head
}

// continuation plays the sandbox for a later run: a clone of the pushed
// branch, files committed on it, a bundle from its tip.
func continuation(t *testing.T, f *sandboxtest.Fixture, slug string, files map[string]string) (start, bundlePath string) {
	t.Helper()
	parent := t.TempDir()
	work := filepath.Join(parent, "repo")
	f.Git(t, parent, "clone", "-q", "--branch", "coder/"+slug, "--single-branch", f.Bare, work)
	start = f.Git(t, work, "rev-parse", "HEAD")
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.Git(t, work, "add", "-A")
	f.Git(t, work, "commit", "-q", "-m", "coder: run 2")
	bundlePath = filepath.Join(parent, slug+".bundle")
	f.Git(t, work, "bundle", "create", "--quiet", bundlePath, start+"..coder/"+slug)
	return start, bundlePath
}

func TestApply_AContinuationFastForwardsThePushedBranch(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	ctx := context.Background()
	tip := pushedRun(t, f, "reader-undo")
	start, b := continuation(t, f, "reader-undo", map[string]string{"run2.go": "package two\n"})
	if start != tip {
		t.Fatalf("the continuation started at %s, not the pushed tip %s", start, tip)
	}
	a, err := Apply(ctx, Opts{Dir: filepath.Join(t.TempDir(), "svc"), CloneURL: f.CloneURL(), Base: "main", Branch: "coder/reader-undo", Bundle: b, Env: f.Env, Continue: true})
	if err != nil {
		t.Fatal(err)
	}
	if a.BaseSHA != tip || a.Commits != 1 || strings.Join(a.Files, ",") != "run2.go" {
		t.Fatalf("applied = %+v; want run 2's one commit from %s", a, tip)
	}
	if err := a.Push(ctx, f.Bare, ""); err != nil {
		t.Fatalf("push: %v", err)
	}
	if head := f.Git(t, f.Bare, "rev-parse", "coder/reader-undo"); head != a.Head {
		t.Errorf("remote head = %s, want %s", head, a.Head)
	}
	if n := f.Git(t, f.Bare, "rev-list", "--count", f.BaseSHA+"..coder/reader-undo"); n != "2" {
		t.Errorf("the branch has %s commits past main, want both runs'", n)
	}
}

func TestApply_AContinuationRefusesABranchThatMovedDuringTheRun(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	pushedRun(t, f, "reader-undo")
	_, b := continuation(t, f, "reader-undo", map[string]string{"run2.go": "package two\n"})
	// Meanwhile the operator pushes to the branch from their machine.
	parent := t.TempDir()
	mine := filepath.Join(parent, "mine")
	f.Git(t, parent, "clone", "-q", "--branch", "coder/reader-undo", f.Bare, mine)
	if err := os.WriteFile(filepath.Join(mine, "operator.go"), []byte("package op\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.Git(t, mine, "add", "-A")
	f.Git(t, mine, "commit", "-q", "-m", "operator's change")
	f.Git(t, mine, "push", "-q", "origin", "coder/reader-undo")
	_, err := Apply(context.Background(), Opts{Dir: filepath.Join(t.TempDir(), "svc"), CloneURL: f.CloneURL(), Base: "main", Branch: "coder/reader-undo", Bundle: b, Env: f.Env, Continue: true})
	if !errors.Is(err, ErrBranchMoved) {
		t.Fatalf("err = %v, want ErrBranchMoved", err)
	}
}

func TestApply_AContinuationNeedsThePushedBranch(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	_, b := sandboxWork(t, f, "reader-undo", map[string]string{"x.go": "package x\n"})
	if _, err := Apply(context.Background(), Opts{Dir: filepath.Join(t.TempDir(), "svc"), CloneURL: f.CloneURL(), Base: "main", Branch: "coder/reader-undo", Bundle: b, Env: f.Env, Continue: true}); err == nil {
		t.Fatal("continued a branch the remote doesn't have")
	}
}
