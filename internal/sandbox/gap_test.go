package sandbox

import (
	"context"
	"path/filepath"
	"testing"
)

// A stop that lands after the run turned working but before the engine
// process started is a stop, not an error.
func TestEngine_StoppedBeforeTheProcessStartsIsStopped(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, sleepBody), host)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir := t.TempDir()
	reason, err := m.engine(ctx, &Run{spec: localSpec(), parser: NewParser()}, Prepared{RepoDir: dir, HomeDir: dir})
	if reason != ReasonStopped || err != nil {
		t.Fatalf("engine = %q, %v; want stopped", reason, err)
	}
}

// The sandbox's clone turns off git's background housekeeping, which
// would race the wipe after a run.
func TestWorkspace_TheCloneRunsNoBackgroundMaintenance(t *testing.T) {
	host, _ := sourceRepo(t)
	e := engine()
	e.GitHost = host
	w := Workspace{Root: filepath.Join(t.TempDir(), "work")}
	env := GitEnv(e, w.HomeDir("reader-undo"))
	p, err := w.Prepare(context.Background(), "reader-undo", e.CloneURL("scheff-of-staff/scheff-reader"), "main", "coder/reader-undo", env)
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"gc.auto": "0", "maintenance.auto": "false"} {
		if got := gitIn(t, p.RepoDir, env, "config", "--local", "--get", k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}
