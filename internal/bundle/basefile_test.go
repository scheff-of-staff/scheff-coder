package bundle

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
)

// commitTo adds files on branch (made from main when new) and pushes it to
// the fixture's bare repository.
func commitTo(t *testing.T, f *sandboxtest.Fixture, branch string, files map[string]string, links map[string]string) {
	t.Helper()
	parent := t.TempDir()
	work := filepath.Join(parent, "repo")
	f.Git(t, parent, "clone", "-q", "--branch", "main", f.Bare, work)
	if branch != "main" {
		f.Git(t, work, "checkout", "-q", "-b", branch)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}
	f.Git(t, work, "add", "-A")
	f.Git(t, work, "commit", "-q", "-m", "files")
	f.Git(t, work, "push", "-q", "origin", branch)
}

func TestReadBaseFile(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	ctx := context.Background()
	opts := func() FetchOpts {
		return FetchOpts{Dir: filepath.Join(t.TempDir(), "guide"), CloneURL: f.CloneURL(), Branch: "main", Env: f.Env}
	}
	if text, found, err := ReadBaseFile(ctx, opts(), "CLAUDE.md", 1000); err != nil || found || text != "" {
		t.Fatalf("absent: %q %v %v", text, found, err)
	}
	commitTo(t, f, "main", map[string]string{"CLAUDE.md": "# Tiny game\nA calm puzzle.\n"}, nil)
	// The thread's branch has its own version: never the one read.
	commitTo(t, f, "coder/x", map[string]string{"CLAUDE.md": "BRANCH VERSION\n"}, nil)
	text, found, err := ReadBaseFile(ctx, opts(), "CLAUDE.md", 1000)
	if err != nil || !found || text != "# Tiny game\nA calm puzzle.\n" {
		t.Fatalf("base: %q %v %v", text, found, err)
	}
	if _, _, err := ReadBaseFile(ctx, opts(), "CLAUDE.md", 5); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Fatalf("over the cap = %v", err)
	}
	if _, _, err := ReadBaseFile(ctx, opts(), "../CLAUDE.md", 1000); err == nil {
		t.Fatal("a path outside the root was read")
	}
	o := opts()
	o.Branch = "main;x"
	if _, _, err := ReadBaseFile(ctx, o, "CLAUDE.md", 1000); err == nil {
		t.Fatal("a bad branch name was used")
	}
}

func TestReadBaseFile_RefusesALink(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	commitTo(t, f, "main", nil, map[string]string{"CLAUDE.md": "/etc/hostname"})
	_, _, err := ReadBaseFile(context.Background(), FetchOpts{Dir: filepath.Join(t.TempDir(), "g"), CloneURL: f.CloneURL(), Branch: "main", Env: f.Env}, "CLAUDE.md", 1000)
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("link = %v", err)
	}
}
