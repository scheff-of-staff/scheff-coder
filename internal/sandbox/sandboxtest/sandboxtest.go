// Package sandboxtest has stand-ins for tests of the sandbox's clients:
// a fixture repository served the way GitHub would serve it, a fake
// engine that behaves as a script says, and a sandbox manager wired to
// both.
package sandboxtest

import (
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
)

// Repo is the fixture's name, as the allowlist would hold it.
const Repo = "scheff-of-staff/scheff-reader"

// InitLine is the engine's opening event.
const InitLine = `{"type":"system","subtype":"init","cwd":"/w","session_id":"s","tools":["Bash","Edit","Read"],"model":"coding-best","permissionMode":"default","apiKeySource":"ANTHROPIC_API_KEY","claude_code_version":"2.1.337"}`

// Engine scripts: what the fake engine does in the clone.
const (
	// HappyBody commits NEW.txt and finishes with a summary.
	HappyBody = `echo '` + InitLine + `'
echo greeting > NEW.txt
git add NEW.txt
git commit -q -m "coder: add NEW.txt"
echo '{"type":"assistant","message":{"model":"claude-x","content":[{"type":"tool_use","id":"t1","name":"Edit","input":{"file_path":"/w/NEW.txt"}}]}}'
echo '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok","is_error":false}]}}'
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":3,"duration_ms":1200,"duration_api_ms":900,"total_cost_usd":0.0123,"result":"Added NEW.txt with a greeting.","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}'
`
	// SleepBody never finishes on its own.
	SleepBody = `echo '` + InitLine + `'
sleep 30
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"late"}'
`
	// BudgetBody is refused by the gateway before any work.
	BudgetBody = `echo '` + InitLine + `'
echo '{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 422 Budget has been exceeded! Key=coder-reader-undo (sk-...abcd) Current cost: 0.0002, Max budget: 0.0001"}]}}'
echo '{"type":"result","subtype":"success","is_error":true,"num_turns":1,"duration_ms":900,"total_cost_usd":0,"api_error_status":422,"result":"API Error: 422","errors":[]}'
exit 1
`
	// TurnsBody commits PART.txt and hits the turn cap.
	TurnsBody = `echo '` + InitLine + `'
echo partial > PART.txt
git add PART.txt
git commit -q -m "coder: partial"
echo '{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":120,"duration_ms":5000,"total_cost_usd":1.5}'
exit 1
`
	// NothingBody finishes without changing anything.
	NothingBody = `echo '` + InitLine + `'
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":2,"total_cost_usd":0.002,"result":"Nothing to do: the feature exists."}'
`
	// DenyBody commits a workflow file next to NEW.txt.
	DenyBody = `echo '` + InitLine + `'
mkdir -p .github/workflows
echo "on: push" > .github/workflows/ci.yml
echo greeting > NEW.txt
git add -A
git commit -q -m "coder: add NEW.txt and a workflow"
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":3,"total_cost_usd":0.02,"result":"Added a workflow."}'
`
	// OtherBody commits OTHER.txt, so a check for NEW.txt fails.
	OtherBody = `echo '` + InitLine + `'
echo other > OTHER.txt
git add OTHER.txt
git commit -q -m "coder: add OTHER.txt"
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":3,"total_cost_usd":0.01,"result":"Added OTHER.txt."}'
`
)

// Fixture is a small repository and a bare clone of it at
// <Root>/scheff-of-staff/scheff-reader.git: Host is the file:// base the
// service clones and pushes through, Bare the bare repository (a push
// target too),
// BaseSHA the one commit on main.
type Fixture struct {
	Root    string
	Host    string
	Bare    string
	BaseSHA string
	Env     []string
}

// NewFixture builds the fixture in a temporary folder.
func NewFixture(t testing.TB) *Fixture {
	t.Helper()
	root := t.TempDir()
	f := &Fixture{Root: root, Host: "file://" + root, Bare: filepath.Join(root, "scheff-of-staff", "scheff-reader.git")}
	f.Env = sandbox.GitEnv(Engine(f, ""), filepath.Join(root, "home"))
	src := filepath.Join(root, "src")
	must(t, os.MkdirAll(src, 0o755))
	f.Git(t, src, "init", "-q", "-b", "main")
	must(t, os.WriteFile(filepath.Join(src, "README.md"), []byte("# fixture\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(src, "Makefile"), []byte("check:\n\t@test -f README.md\n"), 0o644))
	f.Git(t, src, "add", "-A")
	f.Git(t, src, "commit", "-q", "-m", "init")
	f.BaseSHA = f.Git(t, src, "rev-parse", "HEAD")
	must(t, os.MkdirAll(filepath.Dir(f.Bare), 0o755))
	f.Git(t, root, "clone", "-q", "--bare", src, f.Bare)
	return f
}

// CloneURL is the fixture's clone address for Repo.
func (f *Fixture) CloneURL() string { return f.Host + "/" + Repo + ".git" }

// Source packs one branch of the fixture the way the service hands it to
// the sandbox: a bundle holding refs/heads/<branch>.
func (f *Fixture) Source(t testing.TB, branch string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "source.bundle")
	f.Git(t, f.Bare, "bundle", "create", "--quiet", out, "refs/heads/"+branch)
	return out
}

// Git runs git in dir with the fixture's environment and fails the test
// on error. Background housekeeping is off, so no detached git process
// outlives the test's temporary folder.
func (f *Fixture) Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = f.Env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Branches lists the bare repository's branches.
func (f *Fixture) Branches(t testing.TB) []string {
	t.Helper()
	out := f.Git(t, f.Bare, "for-each-ref", "--format=%(refname:short)", "refs/heads/")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// Engine is a sandbox engine pointed at the fixture, with bin as the
// engine executable.
func Engine(f *Fixture, bin string) sandbox.Engine {
	return sandbox.Engine{Binary: bin, BaseURL: "http://litellm.test:4000", SmallModel: "coding-fast",
		GitName: "scheff-coder[bot]", GitEmail: "scheff-coder[bot]@users.noreply.github.com", Path: "/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin"}
}

// FakeEngine writes a stand-in for the engine: a shell script that
// records how it was called in the run's home, then does what body says.
func FakeEngine(t testing.TB, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$HOME/args.txt"
if [ -n "$ANTHROPIC_API_KEY" ]; then : > "$HOME/key-seen"; fi
pwd > "$HOME/cwd.txt"
` + body
	must(t, os.WriteFile(path, []byte(script), 0o700))
	return path
}

// NewManager is a sandbox manager with one slot, a fast clock (a "minute"
// is 50 ms) and a quiet logger.
func NewManager(t testing.TB, f *Fixture, bin string) *sandbox.Manager {
	t.Helper()
	return &sandbox.Manager{Engine: Engine(f, bin), Work: sandbox.Workspace{Root: filepath.Join(t.TempDir(), "work")}, MaxRuns: 1,
		CheckTimeout: 5 * time.Second, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), TimeUnit: 50 * time.Millisecond}
}

// Spec is a valid run spec against the fixture.
func Spec(slug, key string) sandbox.RunSpec {
	return sandbox.RunSpec{Slug: slug, Repo: Repo, Base: "main", Branch: "coder/" + slug, Title: "Reader: Undo on a collapsed card",
		Prompt: "Add an Undo affordance after a card is collapsed.", Check: []string{"test -f NEW.txt"}, Key: key, Model: "coding-best",
		MaxTurns: 120, TimeLimitMin: 60, BudgetUSD: 5}
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
