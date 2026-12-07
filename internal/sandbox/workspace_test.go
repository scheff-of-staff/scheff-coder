package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sourceRepo builds a small repository and a bare clone of it at
// <root>/scheff-of-staff/scheff-reader.git, so that CloneURL with GitHost
// file://<root> finds it. It returns the host and the base commit.
func sourceRepo(t *testing.T) (host, baseSHA string) {
	t.Helper()
	root := t.TempDir()
	env := GitEnv(engine(), filepath.Join(root, "home"))
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(src, "init", "-q", "-b", "main")
	for name, body := range map[string]string{"README.md": "# fixture\n", "Makefile": "check:\n\t@test -f README.md\n"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(src, "add", "-A")
	git(src, "commit", "-q", "-m", "init")
	sha := git(src, "rev-parse", "HEAD")
	bare := filepath.Join(root, "scheff-of-staff", "scheff-reader.git")
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	git(root, "clone", "-q", "--bare", src, bare)
	return "file://" + root, sha
}

func gitIn(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestWorkspace_PrepareClonesWithoutARemote(t *testing.T) {
	host, base := sourceRepo(t)
	e := engine()
	e.GitHost = host
	w := Workspace{Root: filepath.Join(t.TempDir(), "work")}
	env := GitEnv(e, w.HomeDir("reader-undo"))
	p, err := w.Prepare(context.Background(), "reader-undo", e.CloneURL("scheff-of-staff/scheff-reader"), "main", "coder/reader-undo", env)
	if err != nil {
		t.Fatal(err)
	}
	if p.BaseSHA != base || p.RepoDir != w.RepoDir("reader-undo") || p.HomeDir != w.HomeDir("reader-undo") {
		t.Fatalf("prepared = %+v (base %s)", p, base)
	}
	if _, err := os.Stat(filepath.Join(p.RepoDir, "README.md")); err != nil {
		t.Fatal("the clone has no README")
	}
	if got := gitIn(t, p.RepoDir, env, "branch", "--show-current"); got != "coder/reader-undo" {
		t.Errorf("branch = %q", got)
	}
	if got := gitIn(t, p.RepoDir, env, "remote"); got != "" {
		t.Errorf("remotes left: %q", got)
	}
	if st, err := os.Stat(p.HomeDir); err != nil || !st.IsDir() {
		t.Error("no home directory")
	}
	// A second Prepare starts from an empty folder.
	if err := os.WriteFile(filepath.Join(p.RepoDir, "junk.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Prepare(context.Background(), "reader-undo", e.CloneURL("scheff-of-staff/scheff-reader"), "main", "coder/reader-undo", env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p.RepoDir, "junk.txt")); err == nil {
		t.Error("the folder was not emptied")
	}
}

func TestWorkspace_TheRunHasATempFolderItCanRunProgramsFrom(t *testing.T) {
	host, _ := sourceRepo(t)
	e := engine()
	e.GitHost = host
	w := Workspace{Root: filepath.Join(t.TempDir(), "work")}
	home := w.HomeDir("reader-undo")
	env := GitEnv(e, home)
	if _, err := w.Prepare(context.Background(), "reader-undo", e.CloneURL("scheff-of-staff/scheff-reader"), "main", "coder/reader-undo", env); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(TmpDir(home))
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf("temp folder: %v %v", st, err)
	}
	// What go test does: write a program into the temp folder and run it.
	checks, passed := w.RunChecks(context.Background(), "reader-undo",
		[]string{`printf '#!/bin/sh\necho ran\n' > "$TMPDIR/t.sh" && chmod 700 "$TMPDIR/t.sh" && "$TMPDIR/t.sh" && test "$GOTMPDIR" = "$TMPDIR"`},
		env, time.Minute)
	if !passed {
		t.Fatalf("a check could not run a program from its temp folder: %+v", checks)
	}
}

func TestWorkspace_PrepareRefuses(t *testing.T) {
	host, _ := sourceRepo(t)
	e := engine()
	e.GitHost = host
	w := Workspace{Root: filepath.Join(t.TempDir(), "work")}
	env := GitEnv(e, w.HomeDir("x"))
	if _, err := w.Prepare(context.Background(), "Bad Slug", e.CloneURL("scheff-of-staff/scheff-reader"), "main", "coder/x", env); err == nil {
		t.Error("bad slug accepted")
	}
	if _, err := w.Prepare(context.Background(), "x", e.CloneURL("scheff-of-staff/nope"), "main", "coder/x", env); err == nil {
		t.Error("missing repository accepted")
	}
	if _, err := w.Prepare(context.Background(), "x", e.CloneURL("scheff-of-staff/scheff-reader"), "no-such-branch", "coder/x", env); err == nil {
		t.Error("missing base accepted")
	}
	if _, err := (Workspace{}).Prepare(context.Background(), "x", e.CloneURL("scheff-of-staff/scheff-reader"), "main", "coder/x", env); err == nil {
		t.Error("no root accepted")
	}
}

func TestWorkspace_BundleHoldsTheRunsCommits(t *testing.T) {
	host, base := sourceRepo(t)
	e := engine()
	e.GitHost = host
	w := Workspace{Root: filepath.Join(t.TempDir(), "work")}
	env := GitEnv(e, w.HomeDir("reader-undo"))
	ctx := context.Background()
	p, err := w.Prepare(ctx, "reader-undo", e.CloneURL("scheff-of-staff/scheff-reader"), "main", "coder/reader-undo", env)
	if err != nil {
		t.Fatal(err)
	}
	// Nothing done: no bundle.
	b, err := w.Bundle(ctx, "reader-undo", p.BaseSHA, "coder/reader-undo", env)
	if err != nil || b.Commits != 0 || b.Path != "" || len(b.Files) != 0 {
		t.Fatalf("empty bundle = %+v %v", b, err)
	}
	// One commit by the engine, one file left uncommitted.
	if err := os.WriteFile(filepath.Join(p.RepoDir, "undo.go"), []byte("package undo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, p.RepoDir, env, "add", "undo.go")
	gitIn(t, p.RepoDir, env, "commit", "-q", "-m", "add undo")
	if err := os.WriteFile(filepath.Join(p.RepoDir, "README.md"), []byte("# fixture\n\nUndo.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err = w.Bundle(ctx, "reader-undo", p.BaseSHA, "coder/reader-undo", env)
	if err != nil {
		t.Fatal(err)
	}
	if b.Commits != 2 || b.Uncommitted != 1 || b.Size == 0 || b.Path != w.BundlePath("reader-undo") || b.Head == "" || b.Head == base {
		t.Fatalf("bundle = %+v", b)
	}
	if strings.Join(b.Files, ",") != "README.md,undo.go" {
		t.Errorf("files = %v", b.Files)
	}
	if got := gitIn(t, p.RepoDir, env, "log", "-1", "--format=%s"); got != leftoverMessage {
		t.Errorf("leftover commit message = %q", got)
	}
	// The bundle is valid against the base and carries the run's branch.
	verify := gitIn(t, p.RepoDir, env, "bundle", "verify", b.Path)
	if !strings.Contains(verify, base) {
		t.Errorf("bundle verify: %s", verify)
	}
	heads := gitIn(t, p.RepoDir, env, "bundle", "list-heads", b.Path)
	if !strings.Contains(heads, "refs/heads/coder/reader-undo") {
		t.Errorf("bundle heads: %s", heads)
	}
	// Wipe removes everything.
	if err := w.Wipe("reader-undo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(w.Dir("reader-undo")); !os.IsNotExist(err) {
		t.Error("folder still there after Wipe")
	}
	if err := w.Wipe("../x"); err == nil {
		t.Error("Wipe accepted a path")
	}
}

func TestWorkspace_RunChecksReportsEveryCommand(t *testing.T) {
	host, _ := sourceRepo(t)
	e := engine()
	e.GitHost = host
	w := Workspace{Root: filepath.Join(t.TempDir(), "work")}
	env := GitEnv(e, w.HomeDir("reader-undo"))
	ctx := context.Background()
	if _, err := w.Prepare(ctx, "reader-undo", e.CloneURL("scheff-of-staff/scheff-reader"), "main", "coder/reader-undo", env); err != nil {
		t.Fatal(err)
	}
	checks, passed := w.RunChecks(ctx, "reader-undo", []string{"make check", "test -f README.md", " "}, env, 5*time.Second)
	if !passed || len(checks) != 2 || checks[0].ExitCode != 0 || checks[1].ExitCode != 0 {
		t.Fatalf("passing checks = %+v %v", checks, passed)
	}
	checks, passed = w.RunChecks(ctx, "reader-undo", []string{"true", "echo out; echo err >&2; exit 3", "sleep 5"}, env, 150*time.Millisecond)
	if passed || len(checks) != 3 {
		t.Fatalf("failing checks = %+v %v", checks, passed)
	}
	if checks[1].ExitCode != 3 || !strings.Contains(checks[1].Output, "out") || !strings.Contains(checks[1].Output, "err") {
		t.Errorf("exit 3 check = %+v", checks[1])
	}
	if !checks[2].TimedOut || checks[2].ExitCode == 0 || checks[2].DurationMs > 3000 {
		t.Errorf("timed-out check = %+v", checks[2])
	}
	if _, passed := w.RunChecks(ctx, "reader-undo", nil, env, time.Second); passed {
		t.Error("no checks must not pass")
	}
}
