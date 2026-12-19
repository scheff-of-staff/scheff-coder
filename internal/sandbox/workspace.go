package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Workspace is the sandbox's scratch disk: one folder per run holding the
// clone, the engine's home and, at the end, the bundle. A run starts from
// an empty folder and the folder is wiped when the service is done with it.
type Workspace struct {
	Root string
	Git  string // the git executable; default "git"
}

// Prepared describes a fresh clone. BaseSHA is the commit the run starts
// from: the base branch's tip for a thread's first run, the thread's
// branch's tip for a later one.
type Prepared struct {
	RepoDir string `json:"-"`
	HomeDir string `json:"-"`
	BaseSHA string `json:"base_sha"`
}

// Bundle describes the commits a run produced, packed for the service.
type Bundle struct {
	Path        string   `json:"-"`
	Commits     int      `json:"commits"`
	Files       []string `json:"files"`
	Size        int64    `json:"size_bytes"`
	Head        string   `json:"head,omitempty"`
	Uncommitted int      `json:"uncommitted_files,omitempty"` // files the sandbox committed at the end
}

// Check is one of the repository's check commands, run by the sandbox
// after the engine finished.
type Check struct {
	Command    string `json:"command"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Output     string `json:"output,omitempty"` // the last few thousand characters
}

const (
	checkOutputTail = 4000
	leftoverMessage = "coder: changes left uncommitted at the end of the run"
)

func (w Workspace) git() string {
	if w.Git != "" {
		return w.Git
	}
	return "git"
}

// sourcesDir holds the bundles the service uploads, one per run until its
// clone: beside the runs' folders, which a clone empties first. A slug
// never starts with a dot, so it can't be a run's folder.
const sourcesDir = ".sources"

// SourcePath is where slug's next run finds the repository the service
// fetched for it.
func (w Workspace) SourcePath(slug string) string {
	return filepath.Join(w.Root, sourcesDir, slug+".bundle")
}

// bundleHeads are how a git bundle begins, version 2 or 3.
var bundleHeads = []string{"# v2 git bundle\n", "# v3 git bundle\n"}

// PutSource stores the repository the service fetched for slug's next
// run: a git bundle, at most max bytes. It is written beside its place
// and renamed, so a run never clones half a file; a refused upload leaves
// nothing.
func (w Workspace) PutSource(slug string, body io.Reader, max int64) (int64, error) {
	if !slugRe.MatchString(slug) {
		return 0, fmt.Errorf("%w: not a slug", ErrInvalid)
	}
	if w.Root == "" {
		return 0, errors.New("source: no workspace root")
	}
	head := make([]byte, len(bundleHeads[0]))
	if _, err := io.ReadFull(body, head); err != nil || !isBundleHead(string(head)) {
		return 0, fmt.Errorf("%w: not a git bundle", ErrInvalid)
	}
	path := w.SourcePath(slug)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return 0, fmt.Errorf("source: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), slug+".*.part")
	if err != nil {
		return 0, fmt.Errorf("source: %w", err)
	}
	defer os.Remove(tmp.Name()) // a no-op once renamed
	n, err := io.Copy(tmp, io.LimitReader(io.MultiReader(bytes.NewReader(head), body), max+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return 0, fmt.Errorf("source: %w", err)
	case n > max:
		return 0, ErrTooLarge
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return 0, fmt.Errorf("source: %w", err)
	}
	return n, nil
}

func isBundleHead(s string) bool {
	for _, h := range bundleHeads {
		if s == h {
			return true
		}
	}
	return false
}

// Dir is the run's folder; RepoDir the clone, HomeDir the engine's home,
// BundlePath the bundle.
func (w Workspace) Dir(slug string) string        { return filepath.Join(w.Root, slug) }
func (w Workspace) RepoDir(slug string) string    { return filepath.Join(w.Root, slug, "repo") }
func (w Workspace) HomeDir(slug string) string    { return filepath.Join(w.Root, slug, "home") }
func (w Workspace) BundlePath(slug string) string { return filepath.Join(w.Root, slug, slug+".bundle") }

// Prepare empties the run's folder, clones base from source (the bundle
// the service uploaded; any clone address in tests), moves to the run's
// branch and removes the remote: from here on nothing in the clone knows
// where it came from. It is a thread's first run.
func (w Workspace) Prepare(ctx context.Context, slug, source, base, branch string, env []string) (Prepared, error) {
	return w.clone(ctx, slug, source, base, branch, env)
}

// Continue is Prepare for a later run of a thread: it clones the thread's
// own branch as pushed (the earlier runs' commits and any the operator
// added) and stays on it. The run starts at the branch's tip, so its
// bundle holds only its own commits. A branch that isn't the agent's, or
// that the remote doesn't have, is an error: the service only continues a
// thread it has pushed.
func (w Workspace) Continue(ctx context.Context, slug, source, branch string, env []string) (Prepared, error) {
	if !strings.HasPrefix(branch, "coder/") {
		return Prepared{}, errors.New("continue: only the agent's own branch is continued")
	}
	return w.clone(ctx, slug, source, branch, "", env)
}

// clone empties the run's folder and clones one branch, from; newBranch,
// when set, is created from it and checked out.
func (w Workspace) clone(ctx context.Context, slug, source, from, newBranch string, env []string) (Prepared, error) {
	if !slugRe.MatchString(slug) {
		return Prepared{}, errors.New("prepare: not a slug")
	}
	if w.Root == "" {
		return Prepared{}, errors.New("prepare: no workspace root")
	}
	dir, repo, home := w.Dir(slug), w.RepoDir(slug), w.HomeDir(slug)
	w.unlockLocal(slug)
	if err := os.RemoveAll(dir); err != nil {
		return Prepared{}, fmt.Errorf("prepare: %w", err)
	}
	if err := os.MkdirAll(TmpDir(home), 0o700); err != nil {
		return Prepared{}, fmt.Errorf("prepare: %w", err)
	}
	// The clone turns off git's background housekeeping (for the engine's
	// git too): a detached gc would race the wipe after the run.
	if _, err := w.run(ctx, dir, env, "clone", "--quiet", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"--branch", from, "--single-branch", "--", source, "repo"); err != nil {
		return Prepared{}, err
	}
	steps := [][]string{{"remote", "remove", "origin"}, {"config", "commit.gpgsign", "false"}}
	if newBranch != "" {
		steps = append([][]string{{"checkout", "-q", "-b", newBranch}}, steps...)
	}
	for _, args := range steps {
		if _, err := w.run(ctx, repo, env, args...); err != nil {
			return Prepared{}, err
		}
	}
	sha, err := w.run(ctx, repo, env, "rev-parse", "HEAD")
	if err != nil {
		return Prepared{}, err
	}
	return Prepared{RepoDir: repo, HomeDir: home, BaseSHA: sha}, nil
}

// Bundle commits whatever the engine left uncommitted (as its own, plainly
// named commit), counts the commits past the base and, if there are any,
// writes them to a git bundle holding the run's branch.
func (w Workspace) Bundle(ctx context.Context, slug, baseSHA, branch string, env []string) (Bundle, error) {
	repo := w.RepoDir(slug)
	b := Bundle{Files: []string{}}
	status, err := w.run(ctx, repo, env, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return b, err
	}
	if status != "" {
		b.Uncommitted = len(strings.Split(status, "\n"))
		if _, err := w.run(ctx, repo, env, "add", "-A"); err != nil {
			return b, err
		}
		if _, err := w.run(ctx, repo, env, "commit", "-q", "-m", leftoverMessage); err != nil {
			return b, err
		}
	}
	count, err := w.run(ctx, repo, env, "rev-list", "--count", baseSHA+"..HEAD")
	if err != nil {
		return b, err
	}
	if b.Commits, err = strconv.Atoi(count); err != nil {
		return b, fmt.Errorf("bundle: commit count %q", count)
	}
	if b.Commits == 0 {
		return b, nil
	}
	if b.Head, err = w.run(ctx, repo, env, "rev-parse", "HEAD"); err != nil {
		return b, err
	}
	names, err := w.run(ctx, repo, env, "diff", "--name-only", baseSHA, "HEAD")
	if err != nil {
		return b, err
	}
	if names != "" {
		b.Files = strings.Split(names, "\n")
	}
	path := w.BundlePath(slug)
	if _, err := w.run(ctx, repo, env, "bundle", "create", "--quiet", path, baseSHA+".."+branch); err != nil {
		return b, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return b, fmt.Errorf("bundle: %w", err)
	}
	b.Path, b.Size = path, st.Size()
	return b, nil
}

// RunChecks runs the repository's check commands in the clone, one after
// another, each with its own time limit; it reports every one and whether
// all passed.
func (w Workspace) RunChecks(ctx context.Context, slug string, cmds []string, env []string, each time.Duration) ([]Check, bool) {
	repo := w.RepoDir(slug)
	passed := true
	var out []Check
	for _, c := range cmds {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		res := runCheck(ctx, repo, env, c, each)
		if res.ExitCode != 0 {
			passed = false
		}
		out = append(out, res)
	}
	return out, passed && len(out) > 0
}

func runCheck(ctx context.Context, dir string, env []string, command string, limit time.Duration) Check {
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(cctx, "sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = env
	groupKill(cmd)
	t := &tail{limit: checkOutputTail}
	cmd.Stdout, cmd.Stderr = t, t
	started := time.Now()
	err := cmd.Run()
	res := Check{Command: command, DurationMs: time.Since(started).Milliseconds(), Output: t.String(), TimedOut: cctx.Err() == context.DeadlineExceeded}
	switch {
	case err == nil:
		res.ExitCode = 0
	case cmd.ProcessState != nil && cmd.ProcessState.ExitCode() > 0:
		res.ExitCode = cmd.ProcessState.ExitCode()
	default:
		res.ExitCode = -1 // killed, or never started
	}
	return res
}

// Wipe removes the run's folder.
func (w Workspace) Wipe(slug string) error {
	if !slugRe.MatchString(slug) {
		return errors.New("wipe: not a slug")
	}
	w.unlockLocal(slug)
	return os.RemoveAll(w.Dir(slug))
}

func (w Workspace) run(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, w.git(), args...)
	cmd.Dir = dir
	cmd.Env = env
	groupKill(cmd)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, cut(errb.String(), 300))
	}
	return strings.TrimSpace(out.String()), nil
}
