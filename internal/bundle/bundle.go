// Package bundle is the service's git work: the source a run starts from,
// fetched and packed for the sandbox (Fetch); then a bare clone of the
// base branch, the sandbox's bundle fetched into it, the diff inspected
// against the deny paths and the size limit, and the agent's branch
// pushed (Apply, Check, Push). Never any other ref, never by force; a
// token travels in the environment of the one git command that reaches
// GitHub, never on a command line or in a clone's config.
package bundle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
)

var (
	// ErrUnsafe is a diff the service will not push: a deny path, too
	// many files.
	ErrUnsafe = errors.New("unsafe")
	// ErrNoCommits is a run that changed nothing.
	ErrNoCommits = errors.New("no commits")
	// ErrBranchMoved is a later run of a thread whose branch gained
	// commits while it worked (the operator pushed): its commits would not
	// fast-forward.
	ErrBranchMoved = errors.New("the branch changed while the run worked")
)

// Opts is one application.
type Opts struct {
	Dir      string   // the service's scratch folder for this run; emptied first
	CloneURL string   // the repository's public clone address
	Base     string   // the branch the run started from
	Branch   string   // coder/<slug>
	Bundle   string   // the bundle file from the sandbox
	Env      []string // git's environment: proxy if any, no prompts
	Git      string   // the git executable; default "git"
	// AuthHeader, when set, is an http.extraheader value (see the github
	// package) for the clone: a read-only token, which a private
	// repository needs.
	AuthHeader string
	// Continue applies a later run of a thread: the service clones the
	// pushed branch, and the bundle must fast-forward it.
	Continue bool
}

// Applied is the bundle in the service's clone.
type Applied struct {
	Dir     string
	RepoDir string
	Base    string
	Branch  string
	BaseSHA string // where the run started: base's tip, or the pushed branch's for a continuation
	Head    string
	Commits int
	Files   []string

	git string
	env []string
}

// Apply clones the base, verifies and fetches the bundle, and reads the
// diff. It refuses a branch outside coder/, a bundle whose prerequisite
// the repository does not have, and a branch that does not build on base.
func Apply(ctx context.Context, o Opts) (*Applied, error) {
	switch {
	case !strings.HasPrefix(o.Branch, "coder/") || !config.ValidBranch(o.Branch):
		return nil, errors.New("bundle: branch must be coder/<slug>")
	case !config.ValidBranch(o.Base):
		return nil, errors.New("bundle: base is not a branch name")
	case o.Dir == "" || o.CloneURL == "" || o.Bundle == "":
		return nil, errors.New("bundle: dir, clone URL and bundle are required")
	}
	bundlePath, err := filepath.Abs(o.Bundle)
	if err != nil {
		return nil, fmt.Errorf("bundle: %w", err)
	}
	if _, err := os.Stat(bundlePath); err != nil {
		return nil, fmt.Errorf("bundle: %w", err)
	}
	if err := os.RemoveAll(o.Dir); err != nil {
		return nil, fmt.Errorf("bundle: %w", err)
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("bundle: %w", err)
	}
	a := &Applied{Dir: o.Dir, RepoDir: filepath.Join(o.Dir, "repo.git"), Base: o.Base, Branch: o.Branch, git: o.Git, env: o.Env}
	if a.git == "" {
		a.git = "git"
	}
	from := o.Base
	if o.Continue {
		from = o.Branch
	}
	// No background housekeeping in this clone: a detached gc after the
	// bundle's fetch would race the cleanup after the run.
	if _, err := a.run(ctx, o.Dir, authEnv(a.env, o.AuthHeader), "clone", "--quiet", "--bare", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"--branch", from, "--single-branch", "--", o.CloneURL, "repo.git"); err != nil {
		return nil, err
	}
	if _, err := a.run(ctx, a.RepoDir, a.env, "bundle", "verify", "--quiet", bundlePath); err != nil {
		return nil, fmt.Errorf("bundle does not apply to %s: %w", from, err)
	}
	ref := "refs/heads/" + o.Branch
	if a.BaseSHA, err = a.run(ctx, a.RepoDir, a.env, "rev-parse", "--verify", "refs/heads/"+from); err != nil {
		return nil, err
	}
	// The bundle's branch lands on a ref of its own first, so a
	// continuation can check it builds on the branch as it is now.
	const landing = "refs/coder/run"
	if _, err := a.run(ctx, a.RepoDir, a.env, "fetch", "--quiet", "--", bundlePath, ref+":"+landing); err != nil {
		return nil, err
	}
	if a.Head, err = a.run(ctx, a.RepoDir, a.env, "rev-parse", "--verify", landing); err != nil {
		return nil, err
	}
	if _, err := a.run(ctx, a.RepoDir, a.env, "merge-base", "--is-ancestor", a.BaseSHA, a.Head); err != nil {
		if o.Continue {
			return nil, fmt.Errorf("bundle: %w", ErrBranchMoved)
		}
		return nil, fmt.Errorf("bundle: %s does not build on %s", o.Branch, o.Base)
	}
	if o.Continue {
		if _, err := a.run(ctx, a.RepoDir, a.env, "update-ref", ref, a.Head, a.BaseSHA); err != nil {
			return nil, err
		}
	} else if _, err := a.run(ctx, a.RepoDir, a.env, "update-ref", ref, a.Head, ""); err != nil {
		return nil, err
	}
	count, err := a.run(ctx, a.RepoDir, a.env, "rev-list", "--count", a.BaseSHA+".."+a.Head)
	if err != nil {
		return nil, err
	}
	if a.Commits, err = strconv.Atoi(count); err != nil {
		return nil, fmt.Errorf("bundle: commit count %q", count)
	}
	names, err := a.run(ctx, a.RepoDir, a.env, "diff", "--name-only", a.BaseSHA, a.Head)
	if err != nil {
		return nil, err
	}
	a.Files = []string{}
	if names != "" {
		a.Files = strings.Split(names, "\n")
	}
	return a, nil
}

// Check refuses an empty run and a diff that touches a deny path or
// changes more than maxFiles files (0 means no limit). The error names
// the offending files, up to five.
func (a *Applied) Check(deny []string, maxFiles int) error {
	if a.Commits == 0 {
		return ErrNoCommits
	}
	var hits []string
	for _, f := range a.Files {
		if pattern, ok := config.DenyMatch(deny, f); ok {
			hits = append(hits, f+" ("+pattern+")")
		}
	}
	if len(hits) > 0 {
		shown := hits
		if len(shown) > 5 {
			shown = append(shown[:5:5], fmt.Sprintf("and %d more", len(hits)-5))
		}
		return fmt.Errorf("%w: the diff touches a deny path: %s", ErrUnsafe, strings.Join(shown, ", "))
	}
	if maxFiles > 0 && len(a.Files) > maxFiles {
		return fmt.Errorf("%w: %d files changed, more than %d", ErrUnsafe, len(a.Files), maxFiles)
	}
	return nil
}

// Push sends the agent's branch, and only it, to pushURL without force.
// authHeader, when set, is an http.extraheader value (see the github
// package) passed through git's environment.
func (a *Applied) Push(ctx context.Context, pushURL, authHeader string) error {
	if !strings.HasPrefix(a.Branch, "coder/") || !config.ValidBranch(a.Branch) {
		return errors.New("push: only coder/<slug> branches are pushed")
	}
	if pushURL == "" {
		return errors.New("push: no push URL")
	}
	ref := "refs/heads/" + a.Branch
	if _, err := a.run(ctx, a.RepoDir, authEnv(a.env, authHeader), "push", "--quiet", "--", pushURL, ref+":"+ref); err != nil {
		return err
	}
	return nil
}

// authEnv is env with an http.extraheader for one git command, when
// header is set: the token stays out of argv and out of the clone's
// config.
func authEnv(env []string, header string) []string {
	out := append([]string(nil), env...)
	if header != "" {
		out = append(out, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraheader", "GIT_CONFIG_VALUE_0="+header)
	}
	return out
}

// Cleanup removes the scratch folder.
func (a *Applied) Cleanup() error {
	if a.Dir == "" {
		return nil
	}
	return os.RemoveAll(a.Dir)
}

func (a *Applied) run(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	out, err := a.raw(ctx, dir, env, args...)
	return strings.TrimSpace(out), err
}

// raw is run without trimming the output: a file's text as it is.
func (a *Applied) raw(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	git := a.git
	if git == "" {
		git = "git"
	}
	cmd := exec.CommandContext(ctx, git, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.WaitDelay = 5 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, cut(errb.String(), 300))
	}
	return out.String(), nil
}

func cut(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
