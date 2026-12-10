package bundle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
)

// FetchOpts is one fetch of the branch a run starts from.
type FetchOpts struct {
	Dir      string // the service's scratch folder for it; emptied first
	CloneURL string // the repository's clone address
	Branch   string // the base for a thread's first run, coder/<slug> for a later one
	// AuthHeader, when set, is an http.extraheader value for the clone: a
	// read-only token, which a private repository needs.
	AuthHeader string
	Env        []string // git's environment: proxy if any, no prompts
	Git        string   // the git executable; default "git"
}

// SourceName is the bundle's file name in the fetch's folder.
const SourceName = "source.bundle"

// Fetch clones one branch (bare, that branch only) and packs it into a
// bundle for the sandbox, which clones from the bundle and never reaches
// GitHub: no credential enters it. It returns the bundle's path inside
// Dir; the clone it came from is removed. The caller removes Dir.
func Fetch(ctx context.Context, o FetchOpts) (string, error) {
	switch {
	case !config.ValidBranch(o.Branch):
		return "", errors.New("fetch: not a branch name")
	case o.Dir == "" || o.CloneURL == "":
		return "", errors.New("fetch: dir and clone URL are required")
	}
	if err := os.RemoveAll(o.Dir); err != nil {
		return "", fmt.Errorf("fetch: %w", err)
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return "", fmt.Errorf("fetch: %w", err)
	}
	a := &Applied{git: o.Git}
	repo := filepath.Join(o.Dir, "repo.git")
	if _, err := a.run(ctx, o.Dir, authEnv(o.Env, o.AuthHeader), "clone", "--quiet", "--bare", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"--branch", o.Branch, "--single-branch", "--", o.CloneURL, "repo.git"); err != nil {
		return "", err
	}
	path := filepath.Join(o.Dir, SourceName)
	if _, err := a.run(ctx, repo, o.Env, "bundle", "create", "--quiet", path, "refs/heads/"+o.Branch); err != nil {
		return "", err
	}
	if err := os.RemoveAll(repo); err != nil {
		return "", fmt.Errorf("fetch: %w", err)
	}
	return path, nil
}
