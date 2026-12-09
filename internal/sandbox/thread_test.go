package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// threadRepo is sourceRepo with the thread's branch already pushed: one
// commit of an earlier run on coder/reader-undo. It returns the host, the
// base commit and the branch's tip.
func threadRepo(t *testing.T) (host, baseSHA, tipSHA string) {
	t.Helper()
	host, baseSHA = sourceRepo(t)
	root := strings.TrimPrefix(host, "file://")
	bare := filepath.Join(root, "scheff-of-staff", "scheff-reader.git")
	env := GitEnv(engine(), filepath.Join(root, "home"))
	work := filepath.Join(root, "earlier-run")
	gitIn(t, root, env, "clone", "-q", bare, work)
	gitIn(t, work, env, "checkout", "-q", "-b", "coder/reader-undo")
	if err := os.WriteFile(filepath.Join(work, "EARLIER.txt"), []byte("from run 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, work, env, "add", "-A")
	gitIn(t, work, env, "commit", "-q", "-m", "coder: run 1")
	gitIn(t, work, env, "push", "-q", "origin", "coder/reader-undo")
	return host, baseSHA, gitIn(t, work, env, "rev-parse", "HEAD")
}

func TestWorkspace_ContinueChecksOutTheThreadsBranchAsPushed(t *testing.T) {
	host, base, tip := threadRepo(t)
	e := engine()
	e.GitHost = host
	w := Workspace{Root: filepath.Join(t.TempDir(), "work")}
	env := GitEnv(e, w.HomeDir("reader-undo"))
	p, err := w.Continue(context.Background(), "reader-undo", e.CloneURL("scheff-of-staff/scheff-reader"), "coder/reader-undo", env)
	if err != nil {
		t.Fatal(err)
	}
	if p.BaseSHA != tip || p.BaseSHA == base {
		t.Fatalf("the run starts at %s, want the branch's tip %s", p.BaseSHA, tip)
	}
	if got := gitIn(t, p.RepoDir, env, "branch", "--show-current"); got != "coder/reader-undo" {
		t.Errorf("branch = %q", got)
	}
	if _, err := os.Stat(filepath.Join(p.RepoDir, "EARLIER.txt")); err != nil {
		t.Error("the earlier run's work is not in the clone")
	}
	if got := gitIn(t, p.RepoDir, env, "remote"); got != "" {
		t.Errorf("remotes left: %q", got)
	}
	if st, err := os.Stat(TmpDir(p.HomeDir)); err != nil || !st.IsDir() {
		t.Error("no temp folder in the home")
	}
}

func TestWorkspace_ContinueRefusesABranchThatIsNotPushed(t *testing.T) {
	host, _ := sourceRepo(t)
	e := engine()
	e.GitHost = host
	w := Workspace{Root: filepath.Join(t.TempDir(), "work")}
	env := GitEnv(e, w.HomeDir("reader-undo"))
	if _, err := w.Continue(context.Background(), "reader-undo", e.CloneURL("scheff-of-staff/scheff-reader"), "coder/reader-undo", env); err == nil {
		t.Fatal("continued a branch the remote doesn't have")
	}
	if _, err := w.Continue(context.Background(), "reader-undo", e.CloneURL("scheff-of-staff/scheff-reader"), "main", env); err == nil {
		t.Fatal("continued a branch that isn't the agent's")
	}
}

func TestWorkspace_AContinuationsBundleHoldsOnlyItsOwnCommits(t *testing.T) {
	host, _, tip := threadRepo(t)
	e := engine()
	e.GitHost = host
	w := Workspace{Root: filepath.Join(t.TempDir(), "work")}
	env := GitEnv(e, w.HomeDir("reader-undo"))
	p, err := w.Continue(context.Background(), "reader-undo", e.CloneURL("scheff-of-staff/scheff-reader"), "coder/reader-undo", env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.RepoDir, "LATER.txt"), []byte("run 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, p.RepoDir, env, "add", "LATER.txt")
	gitIn(t, p.RepoDir, env, "commit", "-q", "-m", "coder: run 2")
	b, err := w.Bundle(context.Background(), "reader-undo", p.BaseSHA, "coder/reader-undo", env)
	if err != nil {
		t.Fatal(err)
	}
	if b.Commits != 1 || len(b.Files) != 1 || b.Files[0] != "LATER.txt" {
		t.Fatalf("bundle = %+v, want run 2's one commit and file", b)
	}
	// The bundle needs the branch's tip, which the remote has.
	prereq := gitIn(t, p.RepoDir, env, "bundle", "list-heads", b.Path)
	if !strings.Contains(prereq, "refs/heads/coder/reader-undo") {
		t.Errorf("bundle heads: %s", prereq)
	}
	verify := gitIn(t, p.RepoDir, env, "bundle", "verify", b.Path)
	if !strings.Contains(verify, tip) {
		t.Errorf("the bundle's prerequisite is not the branch's tip %s: %s", tip, verify)
	}
}

func TestRunSpec_ValidateTheThread(t *testing.T) {
	s := spec()
	s.Continue, s.Thread = true, "### 2026-12-09T09:00:00Z · operator\n\nThe second one."
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	big := spec()
	big.Thread = strings.Repeat("x", MaxThread+1)
	if big.Validate() == nil {
		t.Error("a thread over the cap was accepted")
	}
	nul := spec()
	nul.Thread = "a\x00b"
	if nul.Validate() == nil {
		t.Error("a thread with a NUL byte was accepted")
	}
}

func TestUserPrompt_TheThreadComesAfterTheBrief(t *testing.T) {
	s := spec()
	if strings.Contains(strings.ToLower(UserPrompt(s)), "thread") {
		t.Error("a first run's prompt talks about a thread")
	}
	s.Continue, s.Thread = true, "### 2026-12-09T11:40:03Z · operator\n\nThe second; keep the old name."
	p := UserPrompt(s)
	brief, thread := strings.Index(p, s.Prompt), strings.Index(p, "keep the old name")
	if brief < 0 || thread < 0 || thread < brief {
		t.Fatalf("want the brief, then the thread:\n%s", p)
	}
	if !strings.HasPrefix(p, "Task: ") {
		t.Error("the prompt must start with a fixed word")
	}
}

func TestSystemPrompt_EndsEveryRunWithAnOutcomeLine(t *testing.T) {
	if PromptVersion != "c3.0" {
		t.Errorf("PromptVersion = %q, want c3.0 for the loop's rules", PromptVersion)
	}
	sys := SystemPrompt(spec())
	for _, want := range []string{"`Outcome: done`", "`Outcome: question`", "`Outcome: continue`", "last line", "`## Questions`",
		"can't be undone", "assumption", "unfinished"} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
}

func TestSystemPrompt_AContinuationKnowsTheBranchHoldsEarlierWork(t *testing.T) {
	first := SystemPrompt(spec())
	if strings.Contains(first, "earlier runs") {
		t.Error("a first run's rules talk about earlier runs")
	}
	s := spec()
	s.Continue, s.Thread = true, "### 2026-12-09T11:40:03Z · operator\n\nGo on."
	sys := SystemPrompt(s)
	for _, want := range []string{"earlier runs", "`git log`", "newest message from the operator", "reports"} {
		if !strings.Contains(sys, want) {
			t.Errorf("a continuation's rules lack %q", want)
		}
	}
}

func TestManager_AContinuationStartsFromTheBranchAndSeesTheThread(t *testing.T) {
	host, _, tip := threadRepo(t)
	m := testManager(t, fakeEngine(t, happyBody), host)
	s := localSpec()
	s.Continue, s.Thread = true, "### 2026-12-09T11:40:03Z · operator\n\nThe second; keep the old name."
	if _, err := m.Start(s); err != nil {
		t.Fatal(err)
	}
	st := waitFor(t, m, s.Slug, finished)
	if st.StopReason != ReasonDone || st.BaseSHA != tip {
		t.Fatalf("status = %+v, want done from %s", st, tip)
	}
	if st.Bundle == nil || st.Bundle.Commits != 1 || len(st.Bundle.Files) != 1 || st.Bundle.Files[0] != "NEW.txt" {
		t.Fatalf("bundle = %+v, want this run's one commit", st.Bundle)
	}
	if args := readHome(t, m, s.Slug, "args.txt"); !strings.Contains(args, "keep the old name") {
		t.Error("the thread did not reach the engine")
	}
}
