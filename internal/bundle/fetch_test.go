package bundle

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
)

// recordingGit is a git that notes each call's verb and whether the auth
// header came through the environment, then runs the real git. A token
// on the command line is noted too.
func recordingGit(t *testing.T) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	bin, log = filepath.Join(dir, "git"), filepath.Join(dir, "calls.txt")
	script := `#!/bin/sh
case "$*" in *ghs_*) echo "token on the command line" >> "` + log + `";; esac
echo "$1 ${GIT_CONFIG_KEY_0:-none} ${GIT_CONFIG_VALUE_0:+header}" >> "` + log + `"
exec git "$@"
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func calls(t *testing.T, log string) string {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFetch_BundlesTheBranchForTheSandbox(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	git, log := recordingGit(t)
	dir := filepath.Join(t.TempDir(), "source")
	path, err := Fetch(context.Background(), FetchOpts{Dir: dir, CloneURL: f.CloneURL(), Branch: "main",
		AuthHeader: "AUTHORIZATION: basic ghs_secret", Env: f.Env, Git: git})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) != dir {
		t.Errorf("bundle at %s, want inside %s", path, dir)
	}
	// Only the bundle is left: the clone it came from is gone.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Errorf("left in the folder: %v", entries)
	}
	// It clones as the sandbox will: one branch, at the base.
	out := filepath.Join(t.TempDir(), "repo")
	f.Git(t, filepath.Dir(out), "clone", "-q", "--branch", "main", "--single-branch", path, out)
	if got := f.Git(t, out, "rev-parse", "HEAD"); got != f.BaseSHA {
		t.Errorf("HEAD = %s, want %s", got, f.BaseSHA)
	}
	c := calls(t, log)
	if strings.Contains(c, "token on the command line") {
		t.Error("the token was on a command line")
	}
	if !strings.Contains(c, "clone http.extraheader header") {
		t.Errorf("the clone did not get the header through the environment:\n%s", c)
	}
	if strings.Contains(c, "bundle http.extraheader") {
		t.Error("a local step got the header")
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "ghs_secret") {
		t.Error("the token is in the bundle")
	}
}

func TestFetch_TheThreadsBranch(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	work, _ := sandboxWork(t, f, "reader-undo", map[string]string{"EARLIER.txt": "run 1\n"})
	f.Git(t, work, "push", "-q", f.Bare, "coder/reader-undo")
	tip := f.Git(t, work, "rev-parse", "HEAD")
	path, err := Fetch(context.Background(), FetchOpts{Dir: filepath.Join(t.TempDir(), "source"), CloneURL: f.CloneURL(), Branch: "coder/reader-undo", Env: f.Env})
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "repo")
	f.Git(t, filepath.Dir(out), "clone", "-q", "--branch", "coder/reader-undo", "--single-branch", path, out)
	if got := f.Git(t, out, "rev-parse", "HEAD"); got != tip {
		t.Errorf("HEAD = %s, want the branch's tip %s", got, tip)
	}
}

func TestFetch_Refusals(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	ctx := context.Background()
	dir := func() string { return filepath.Join(t.TempDir(), "source") }
	for name, o := range map[string]FetchOpts{
		"bad branch":     {Dir: dir(), CloneURL: f.CloneURL(), Branch: "a b", Env: f.Env},
		"no dir":         {CloneURL: f.CloneURL(), Branch: "main", Env: f.Env},
		"no clone URL":   {Dir: dir(), Branch: "main", Env: f.Env},
		"missing branch": {Dir: dir(), CloneURL: f.CloneURL(), Branch: "develop", Env: f.Env},
		"no repository":  {Dir: dir(), CloneURL: f.Host + "/scheff-of-staff/nope.git", Branch: "main", Env: f.Env},
	} {
		if _, err := Fetch(ctx, o); err == nil {
			t.Errorf("%s: fetched", name)
		}
	}
}

// The service's clone before it applies the sandbox's bundle reads a
// repository that may be private: the header rides in the environment.
func TestApply_ClonesWithTheHeaderInTheEnvironment(t *testing.T) {
	f := sandboxtest.NewFixture(t)
	git, log := recordingGit(t)
	_, bundlePath := sandboxWork(t, f, "reader-undo", map[string]string{"undo.go": "package undo\n"})
	a, err := Apply(context.Background(), Opts{Dir: filepath.Join(t.TempDir(), "svc"), CloneURL: f.CloneURL(), Base: "main", Branch: "coder/reader-undo",
		Bundle: bundlePath, Env: f.Env, Git: git, AuthHeader: "AUTHORIZATION: basic ghs_secret"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Cleanup()
	c := calls(t, log)
	if strings.Contains(c, "token on the command line") || !strings.Contains(c, "clone http.extraheader header") {
		t.Errorf("calls:\n%s", c)
	}
	if strings.Contains(c, "fetch http.extraheader") || strings.Contains(c, "diff http.extraheader") {
		t.Error("a local step got the header")
	}
	if cfg, _ := os.ReadFile(filepath.Join(a.RepoDir, "config")); strings.Contains(string(cfg), "ghs_secret") {
		t.Error("the token was written to the clone's config")
	}
}
