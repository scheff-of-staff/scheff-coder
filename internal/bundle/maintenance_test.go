package bundle

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
)

// git may run its housekeeping in the background after a fetch; in the
// service's scratch clone that races the cleanup after every run (and a
// test's temporary folder). The clone turns it off for itself.
func TestApply_TheCloneRunsNoBackgroundMaintenance(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	_, bundlePath := sandboxWork(t, f, "reader-undo", map[string]string{"notes.txt": "a note\n"})
	a, err := Apply(context.Background(), Opts{Dir: filepath.Join(t.TempDir(), "svc"), CloneURL: f.CloneURL(), Base: "main",
		Branch: "coder/reader-undo", Bundle: bundlePath, Env: f.Env})
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"gc.auto": "0", "maintenance.auto": "false"} {
		if got := f.Git(t, a.RepoDir, "config", "--local", "--get", k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}
