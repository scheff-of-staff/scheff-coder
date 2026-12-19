package bundle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
)

// ReadBaseFile reads one file as it is at the tip of o.Branch (the base a
// run works against), from a shallow clone in o.Dir that it removes after.
// It is how the service reads a repository's CLAUDE.md: from the branch
// only the operator's merges change, never from the thread's branch. A
// missing file is not found; a link, a folder or more than max bytes is an
// error.
func ReadBaseFile(ctx context.Context, o FetchOpts, file string, max int) (string, bool, error) {
	clean := path.Clean(file)
	switch {
	case !config.ValidBranch(o.Branch):
		return "", false, errors.New("base file: not a branch name")
	case o.Dir == "" || o.CloneURL == "":
		return "", false, errors.New("base file: dir and clone URL are required")
	case file == "" || clean != file || strings.HasPrefix(clean, "../") || clean == ".." || path.IsAbs(clean):
		return "", false, errors.New("base file: not a path inside the repository")
	}
	if err := os.RemoveAll(o.Dir); err != nil {
		return "", false, fmt.Errorf("base file: %w", err)
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return "", false, fmt.Errorf("base file: %w", err)
	}
	defer os.RemoveAll(o.Dir)
	a := &Applied{git: o.Git}
	repo := filepath.Join(o.Dir, "repo.git")
	if _, err := a.run(ctx, o.Dir, authEnv(o.Env, o.AuthHeader), "clone", "--quiet", "--bare", "--depth", "1", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"--branch", o.Branch, "--single-branch", "--", o.CloneURL, "repo.git"); err != nil {
		return "", false, err
	}
	entry, err := a.run(ctx, repo, o.Env, "ls-tree", "HEAD", "--", clean)
	if err != nil {
		return "", false, err
	}
	if entry == "" {
		return "", false, nil
	}
	// "<mode> <type> <object>\t<path>"
	meta, _, _ := strings.Cut(entry, "\t")
	fields := strings.Fields(meta)
	if len(fields) != 3 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
		return "", false, fmt.Errorf("base file: %s is not a regular file", clean)
	}
	size, err := a.run(ctx, repo, o.Env, "cat-file", "-s", fields[2])
	if err != nil {
		return "", false, err
	}
	n, err := strconv.Atoi(size)
	if err != nil {
		return "", false, fmt.Errorf("base file: size %q", size)
	}
	if n > max {
		return "", false, fmt.Errorf("base file: %s is %d bytes, more than %d", clean, n, max)
	}
	text, err := a.raw(ctx, repo, o.Env, "cat-file", "blob", fields[2])
	if err != nil {
		return "", false, err
	}
	return text, true, nil
}
