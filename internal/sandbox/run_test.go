package sandbox

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeEngine writes a stand-in for the engine: a shell script that records
// how it was called (arguments, whether the key was in its environment,
// its working directory) in the run's home, then does what body says.
func fakeEngine(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$HOME/args.txt"
if [ -n "$ANTHROPIC_API_KEY" ]; then : > "$HOME/key-seen"; fi
pwd > "$HOME/cwd.txt"
` + body
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

const happyBody = `echo '` + initLine + `'
echo greeting > NEW.txt
git add NEW.txt
git commit -q -m "coder: add NEW.txt"
echo '{"type":"assistant","message":{"model":"claude-x","content":[{"type":"tool_use","id":"t1","name":"Edit","input":{"file_path":"/w/NEW.txt"}}]}}'
echo '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok","is_error":false}]}}'
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":3,"duration_ms":1200,"duration_api_ms":900,"total_cost_usd":0.0123,"result":"Added NEW.txt with a greeting.","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}'
`

const sleepBody = `echo '` + initLine + `'
sleep 30
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"late"}'
`

const budgetBody = `echo '` + initLine + `'
echo '{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 422 Budget has been exceeded! Key=coder-reader-undo (sk-...abcd) Current cost: 0.0002, Max budget: 0.0001"}]}}'
echo '{"type":"result","subtype":"success","is_error":true,"num_turns":1,"duration_ms":900,"total_cost_usd":0,"api_error_status":422,"result":"API Error: 422","errors":[]}'
exit 1
`

const turnsBody = `echo '` + initLine + `'
echo partial > PART.txt
git add PART.txt
git commit -q -m "coder: partial"
echo '{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":120,"duration_ms":5000,"total_cost_usd":1.5}'
exit 1
`

const leftoverBody = `echo '` + initLine + `'
echo draft > DRAFT.txt
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"Left a draft."}'
`

func testManager(t *testing.T, bin string) *Manager {
	t.Helper()
	e := engine()
	e.Binary, e.Proxy = bin, ""
	return &Manager{Engine: e, Work: Workspace{Root: filepath.Join(t.TempDir(), "work")}, MaxRuns: 1, CheckTimeout: 5 * time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), TimeUnit: 50 * time.Millisecond}
}

func localSpec() RunSpec {
	s := spec()
	s.Check = []string{"test -f README.md", "make check"}
	return s
}

func waitFor(t *testing.T, m *Manager, slug string, want func(Status) bool) Status {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		st, err := m.Status(slug)
		if err != nil {
			t.Fatal(err)
		}
		if want(st) {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	st, _ := m.Status(slug)
	t.Fatalf("timed out waiting; last status %+v", st)
	return st
}

func finished(st Status) bool { return st.State == StateFinished }

func readHome(t *testing.T, m *Manager, slug, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(m.Work.HomeDir(slug), name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return strings.TrimSpace(string(b))
}

func TestManager_HappyRun(t *testing.T) {
	host, base := sourceRepo(t)
	m := testManager(t, fakeEngine(t, happyBody))
	st, err := start(t, m, host, localSpec())
	if err != nil {
		t.Fatal(err)
	}
	if st.State != StateCloning || st.Slug != "reader-undo" || st.PromptVersion != PromptVersion {
		t.Fatalf("start = %+v", st)
	}
	fin := waitFor(t, m, "reader-undo", finished)
	if fin.StopReason != ReasonDone || fin.Error != "" || fin.Finished == nil || fin.BaseSHA != base {
		t.Fatalf("finished = %+v", fin)
	}
	if fin.Bundle == nil || fin.Bundle.Commits != 1 || strings.Join(fin.Bundle.Files, ",") != "NEW.txt" || fin.Bundle.Size == 0 {
		t.Fatalf("bundle = %+v", fin.Bundle)
	}
	if fin.ChecksPassed == nil || !*fin.ChecksPassed || len(fin.Checks) != 2 {
		t.Fatalf("checks = %+v %v", fin.Checks, fin.ChecksPassed)
	}
	e := fin.Engine
	if e == nil || e.Result == nil || e.Result.CostUSD != 0.0123 || e.Result.Turns != 3 || e.Init == nil || e.Init.Version != "2.1.337" || e.Tools["Edit"] != 1 {
		t.Fatalf("engine = %+v", e)
	}
	if fin.FinalText != "Added NEW.txt with a greeting." {
		t.Errorf("final text = %q", fin.FinalText)
	}
	// The engine was called as designed: bare, with the allowlist, in the
	// clone, with the key in its environment and nowhere on its command line.
	args := readHome(t, m, "reader-undo", "args.txt")
	for _, want := range []string{"--bare", "--allowedTools", "Bash(make check)", "--append-system-prompt", "--max-turns\n120", "--model\ncoding-best"} {
		if !strings.Contains(args, want) {
			t.Errorf("args lack %q", want)
		}
	}
	if strings.Contains(args, "sk-run-key") {
		t.Error("the key reached the command line")
	}
	if _, err := os.Stat(filepath.Join(m.Work.HomeDir("reader-undo"), "key-seen")); err != nil {
		t.Error("the engine did not see the key")
	}
	cwd, _ := filepath.EvalSymlinks(readHome(t, m, "reader-undo", "cwd.txt"))
	repo, _ := filepath.EvalSymlinks(m.Work.RepoDir("reader-undo"))
	if cwd != repo {
		t.Errorf("engine cwd = %s, want %s", cwd, repo)
	}
	// The record never carries the key or the prompt.
	raw, _ := json.Marshal(fin)
	for _, never := range []string{"sk-run-key", "Add an Undo affordance"} {
		if strings.Contains(string(raw), never) {
			t.Errorf("status carries %q", never)
		}
	}
	if path, err := m.BundlePath("reader-undo"); err != nil || path != m.Work.BundlePath("reader-undo") {
		t.Errorf("bundle path = %q %v", path, err)
	}
	if err := m.Stop("reader-undo"); err != ErrState {
		t.Errorf("stop after finish = %v", err)
	}
	if err := m.Delete("reader-undo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.Work.Dir("reader-undo")); !os.IsNotExist(err) {
		t.Error("folder still there after Delete")
	}
	if _, err := m.Status("reader-undo"); err != ErrNotFound {
		t.Errorf("status after delete = %v", err)
	}
	if m.Running() != 0 {
		t.Error("still counted as running")
	}
}

func TestManager_TimeLimitStopsTheEngineAndKeepsNothingUncommitted(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, sleepBody))
	s := localSpec()
	s.TimeLimitMin = 2 // 100 ms with the test's unit
	if _, err := start(t, m, host, s); err != nil {
		t.Fatal(err)
	}
	fin := waitFor(t, m, "reader-undo", finished)
	if fin.StopReason != ReasonTime || fin.ElapsedMs > 15000 {
		t.Fatalf("finished = %+v", fin)
	}
	if fin.Bundle == nil || fin.Bundle.Commits != 0 || fin.ChecksPassed != nil {
		t.Errorf("bundle/checks = %+v %v", fin.Bundle, fin.ChecksPassed)
	}
	if _, err := m.BundlePath("reader-undo"); err != ErrNoBundle {
		t.Errorf("bundle path = %v", err)
	}
}

func TestManager_StopEndsTheRunAndRefusesWhileActive(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, sleepBody))
	if _, err := start(t, m, host, localSpec()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "reader-undo", func(st Status) bool { return st.State == StateWorking })
	if _, err := m.Start(localSpec()); err != ErrExists {
		t.Errorf("second start = %v", err)
	}
	other := localSpec()
	other.Slug, other.Branch = "other", "coder/other"
	if _, err := m.Start(other); err != ErrFull {
		t.Errorf("start while full = %v", err)
	}
	if err := m.Delete("reader-undo"); err != ErrState {
		t.Errorf("delete while active = %v", err)
	}
	if _, err := m.BundlePath("reader-undo"); err != ErrState {
		t.Errorf("bundle while active = %v", err)
	}
	if err := m.Stop("reader-undo"); err != nil {
		t.Fatal(err)
	}
	fin := waitFor(t, m, "reader-undo", finished)
	if fin.StopReason != ReasonStopped || fin.ElapsedMs > 15000 {
		t.Fatalf("finished = %+v", fin)
	}
	if _, err := start(t, m, host, other); err != nil {
		t.Errorf("start after the slot freed = %v", err)
	}
	m.Stop("other") //nolint:errcheck
	waitFor(t, m, "other", finished)
}

func TestManager_StopWhileCloningIsStopped(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, happyBody))
	// A git that takes its time over the clone.
	slow := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nif [ \"$1\" = clone ]; then sleep 30; fi\nexec git \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	m.Work.Git = slow
	if _, err := start(t, m, host, localSpec()); err != nil {
		t.Fatal(err)
	}
	if err := m.Stop("reader-undo"); err != nil {
		t.Fatal(err)
	}
	fin := waitFor(t, m, "reader-undo", finished)
	if fin.StopReason != ReasonStopped || fin.Error != "" || fin.Engine != nil || fin.Bundle != nil {
		t.Fatalf("finished = %+v", fin)
	}
}

func TestManager_BudgetAndTurnCapAreToldApart(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, budgetBody))
	if _, err := start(t, m, host, localSpec()); err != nil {
		t.Fatal(err)
	}
	fin := waitFor(t, m, "reader-undo", finished)
	if fin.StopReason != ReasonBudget || fin.Engine.BudgetHit == nil || fin.Engine.BudgetHit.Where != "synthetic" {
		t.Fatalf("budget run = %+v", fin)
	}
	m2 := testManager(t, fakeEngine(t, turnsBody))
	if _, err := start(t, m2, host, localSpec()); err != nil {
		t.Fatal(err)
	}
	fin = waitFor(t, m2, "reader-undo", finished)
	if fin.StopReason != ReasonTurns || fin.Bundle == nil || fin.Bundle.Commits != 1 {
		t.Fatalf("turns run = %+v", fin)
	}
	// Partial work still gets the checks.
	if fin.ChecksPassed == nil || !*fin.ChecksPassed {
		t.Errorf("checks on partial work = %+v", fin.Checks)
	}
}

func TestManager_LeftoverChangesAreCommitted(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, leftoverBody))
	if _, err := start(t, m, host, localSpec()); err != nil {
		t.Fatal(err)
	}
	fin := waitFor(t, m, "reader-undo", finished)
	if fin.StopReason != ReasonDone || fin.Bundle == nil || fin.Bundle.Commits != 1 || fin.Bundle.Uncommitted != 1 || strings.Join(fin.Bundle.Files, ",") != "DRAFT.txt" {
		t.Fatalf("leftover run = %+v %+v", fin, fin.Bundle)
	}
}

func TestManager_CloneFailureIsAnError(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, happyBody))
	putSource(t, m, host, "reader-undo", "main")
	s := localSpec()
	s.Base = "gone"
	if _, err := m.Start(s); err != nil {
		t.Fatal(err)
	}
	fin := waitFor(t, m, "reader-undo", finished)
	if fin.StopReason != ReasonError || !strings.HasPrefix(fin.Error, "clone:") || fin.Engine != nil || fin.Bundle != nil {
		t.Fatalf("clone failure = %+v", fin)
	}
}

func TestManager_StartRefusesABadSpec(t *testing.T) {
	m := testManager(t, "claude")
	s := localSpec()
	s.Key = ""
	_, err := m.Start(s)
	if err == nil || !strings.Contains(err.Error(), "key") {
		t.Fatalf("err = %v", err)
	}
	if m.Running() != 0 {
		t.Error("a refused run counts")
	}
}

func TestManager_TranscriptIsKeptWhenAsked(t *testing.T) {
	host, _ := sourceRepo(t)
	m := testManager(t, fakeEngine(t, happyBody))
	m.Transcripts = filepath.Join(t.TempDir(), "transcripts")
	if _, err := start(t, m, host, localSpec()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "reader-undo", finished)
	files, err := filepath.Glob(filepath.Join(m.Transcripts, "reader-undo-*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("transcripts = %v %v", files, err)
	}
	st, _ := os.Stat(files[0])
	if st.Mode().Perm() != 0o600 {
		t.Errorf("transcript mode = %o", st.Mode().Perm())
	}
	b, _ := os.ReadFile(files[0])
	if !strings.Contains(string(b), `"subtype":"init"`) || !strings.Contains(string(b), `"type":"result"`) {
		t.Error("transcript lacks the stream")
	}
}

func TestStopReason(t *testing.T) {
	ok := Summary{Result: &Result{Subtype: "success"}}
	cases := []struct {
		name            string
		s               Summary
		timedOut, stopd bool
		want            string
	}{
		{"done", ok, false, false, ReasonDone},
		{"stopped wins", ok, true, true, ReasonStopped},
		{"time", ok, true, false, ReasonTime},
		{"budget", Summary{BudgetHit: &BudgetHit{Where: "stderr"}, Result: &Result{Subtype: "success", IsError: true}}, false, false, ReasonBudget},
		{"turns", Summary{Result: &Result{Subtype: "error_max_turns", IsError: true}}, false, false, ReasonTurns},
		{"api error", Summary{Result: &Result{Subtype: "success", IsError: true}}, false, false, ReasonError},
		{"no result", Summary{}, false, false, ReasonError},
	}
	for _, c := range cases {
		if got := stopReason(c.s, c.timedOut, c.stopd); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestLineWriterAndTail(t *testing.T) {
	var got []string
	w := &lineWriter{max: 8, fn: func(s string) { got = append(got, s) }}
	w.Write([]byte("ab"))
	w.Write([]byte("c\nde\n"))
	w.Write([]byte("0123456789"))
	w.Write([]byte("x"))
	w.Flush()
	if strings.Join(got, "|") != "abc|de|0123456789|x" {
		t.Errorf("lines = %q", got)
	}
	tl := &tail{limit: 5}
	tl.Write([]byte("abcdefg"))
	tl.Write([]byte("hi"))
	if tl.String() != "efghi" {
		t.Errorf("tail = %q", tl.String())
	}
}
