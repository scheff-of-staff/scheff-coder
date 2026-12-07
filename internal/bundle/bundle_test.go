package bundle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
)

// sandboxWork plays the sandbox: a clone of the fixture on coder/<slug>
// with the given files committed, and a bundle of base..branch.
func sandboxWork(t *testing.T, f *sandboxtest.Fixture, slug string, files map[string]string) (work, bundlePath string) {
	t.Helper()
	parent := t.TempDir()
	work = filepath.Join(parent, "repo")
	f.Git(t, parent, "clone", "-q", "--branch", "main", f.Bare, work)
	f.Git(t, work, "checkout", "-q", "-b", "coder/"+slug)
	for name, body := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(work, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.Git(t, work, "add", "-A")
	f.Git(t, work, "commit", "-q", "-m", "coder: changes")
	bundlePath = filepath.Join(parent, slug+".bundle")
	f.Git(t, work, "bundle", "create", "--quiet", bundlePath, f.BaseSHA+"..coder/"+slug)
	return work, bundlePath
}

func TestApplyCheckPush(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	ctx := context.Background()
	work, bundlePath := sandboxWork(t, f, "reader-undo", map[string]string{"undo.go": "package undo\n", "README.md": "# fixture\n\nUndo.\n"})
	a, err := Apply(ctx, Opts{Dir: filepath.Join(t.TempDir(), "svc"), CloneURL: f.CloneURL(), Base: "main", Branch: "coder/reader-undo", Bundle: bundlePath, Env: f.Env})
	if err != nil {
		t.Fatal(err)
	}
	if a.Commits != 1 || a.BaseSHA != f.BaseSHA || a.Head == "" || a.Head == f.BaseSHA || strings.Join(a.Files, ",") != "README.md,undo.go" {
		t.Fatalf("applied = %+v", a)
	}
	if err := a.Check(config.DefaultDenyPaths, 200); err != nil {
		t.Fatalf("check: %v", err)
	}
	if err := a.Check(config.DefaultDenyPaths, 1); !errors.Is(err, ErrUnsafe) || !strings.Contains(err.Error(), "2 files") {
		t.Fatalf("size check = %v", err)
	}
	if err := a.Push(ctx, f.Bare, ""); err != nil {
		t.Fatalf("push: %v", err)
	}
	if got := f.Branches(t); strings.Join(got, ",") != "coder/reader-undo,main" {
		t.Fatalf("branches after push = %v", got)
	}
	if head := f.Git(t, f.Bare, "rev-parse", "coder/reader-undo"); head != a.Head {
		t.Errorf("pushed head = %s, want %s", head, a.Head)
	}
	// Pushing the same again is fine; a rewritten branch is refused (no force).
	if err := a.Push(ctx, f.Bare, ""); err != nil {
		t.Fatalf("second push: %v", err)
	}
	f.Git(t, work, "commit", "-q", "--amend", "-m", "rewritten")
	rewritten := filepath.Join(t.TempDir(), "rewritten.bundle")
	f.Git(t, work, "bundle", "create", "--quiet", rewritten, f.BaseSHA+"..coder/reader-undo")
	b, err := Apply(ctx, Opts{Dir: filepath.Join(t.TempDir(), "svc2"), CloneURL: f.CloneURL(), Base: "main", Branch: "coder/reader-undo", Bundle: rewritten, Env: f.Env})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Push(ctx, f.Bare, ""); err == nil {
		t.Fatal("a non-fast-forward push went through")
	}
	if head := f.Git(t, f.Bare, "rev-parse", "coder/reader-undo"); head != a.Head {
		t.Errorf("the branch moved: %s", head)
	}
	if err := a.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.Dir); !os.IsNotExist(err) {
		t.Error("folder still there after Cleanup")
	}
}

func TestPush_WithAuthHeaderInTheEnvironment(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	ctx := context.Background()
	_, bundlePath := sandboxWork(t, f, "auth", map[string]string{"a.txt": "a\n"})
	a, err := Apply(ctx, Opts{Dir: filepath.Join(t.TempDir(), "svc"), CloneURL: f.CloneURL(), Base: "main", Branch: "coder/auth", Bundle: bundlePath, Env: f.Env})
	if err != nil {
		t.Fatal(err)
	}
	// A file:// push ignores the header, but the environment must take it
	// without upsetting git.
	if err := a.Push(ctx, f.Bare, "AUTHORIZATION: basic eC1hY2Nlc3MtdG9rZW46Z2hzX3NlY3JldA=="); err != nil {
		t.Fatalf("push with header: %v", err)
	}
	if !strings.Contains(strings.Join(f.Branches(t), ","), "coder/auth") {
		t.Fatal("branch not pushed")
	}
}

func TestApply_Refuses(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	ctx := context.Background()
	work, bundlePath := sandboxWork(t, f, "x", map[string]string{"a.txt": "a\n"})
	dir := func() string { return filepath.Join(t.TempDir(), "svc") }
	cases := map[string]Opts{
		"branch outside coder/": {Dir: dir(), CloneURL: f.CloneURL(), Base: "main", Branch: "main", Bundle: bundlePath, Env: f.Env},
		"bad base":              {Dir: dir(), CloneURL: f.CloneURL(), Base: "a b", Branch: "coder/x", Bundle: bundlePath, Env: f.Env},
		"missing base":          {Dir: dir(), CloneURL: f.CloneURL(), Base: "develop", Branch: "coder/x", Bundle: bundlePath, Env: f.Env},
		"no bundle":             {Dir: dir(), CloneURL: f.CloneURL(), Base: "main", Branch: "coder/x", Bundle: filepath.Join(t.TempDir(), "none.bundle"), Env: f.Env},
		"no dir":                {CloneURL: f.CloneURL(), Base: "main", Branch: "coder/x", Bundle: bundlePath, Env: f.Env},
		"unknown repository":    {Dir: dir(), CloneURL: f.Host + "/scheff-of-staff/nope.git", Base: "main", Branch: "coder/x", Bundle: bundlePath, Env: f.Env},
	}
	for name, o := range cases {
		if _, err := Apply(ctx, o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A bundle whose prerequisite the repository does not have.
	f.Git(t, work, "commit", "-q", "--allow-empty", "-m", "second")
	orphan := filepath.Join(t.TempDir(), "orphan.bundle")
	f.Git(t, work, "bundle", "create", "--quiet", orphan, "coder/x~1..coder/x")
	if _, err := Apply(ctx, Opts{Dir: dir(), CloneURL: f.CloneURL(), Base: "main", Branch: "coder/x", Bundle: orphan, Env: f.Env}); err == nil {
		t.Error("a bundle missing its prerequisite was applied")
	}
	// A bundle holding another branch name than the one asked for.
	if _, err := Apply(ctx, Opts{Dir: dir(), CloneURL: f.CloneURL(), Base: "main", Branch: "coder/other", Bundle: bundlePath, Env: f.Env}); err == nil {
		t.Error("a bundle for another branch was applied")
	}
}

func TestCheck_DenyPathsAndEmpty(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	ctx := context.Background()
	_, bundlePath := sandboxWork(t, f, "deny", map[string]string{".github/workflows/ci.yml": "on: push\n", "certs/server.pem": "x\n", "ok.txt": "ok\n"})
	a, err := Apply(ctx, Opts{Dir: filepath.Join(t.TempDir(), "svc"), CloneURL: f.CloneURL(), Base: "main", Branch: "coder/deny", Bundle: bundlePath, Env: f.Env})
	if err != nil {
		t.Fatal(err)
	}
	err = a.Check(config.DefaultDenyPaths, 200)
	if !errors.Is(err, ErrUnsafe) || !strings.Contains(err.Error(), ".github/workflows/ci.yml") || !strings.Contains(err.Error(), "certs/server.pem") || strings.Contains(err.Error(), "ok.txt") {
		t.Fatalf("deny check = %v", err)
	}
	if err := (&Applied{Branch: "coder/x"}).Check(config.DefaultDenyPaths, 200); !errors.Is(err, ErrNoCommits) {
		t.Errorf("empty check = %v", err)
	}
	if err := (&Applied{Branch: "main", Commits: 1}).Push(ctx, f.Bare, ""); err == nil {
		t.Error("push of a non-coder branch went through")
	}
}
