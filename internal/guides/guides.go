// Package guides reads the operator's texts for a coding run from the
// vault: the overall guide (06_Reference/coding/CLAUDE.md) and a
// repository's prompt files (06_Reference/coding/local/<owner>--<name>/).
// It only reads, only there, only regular files (never a link), and
// refuses what is over the run's caps rather than cutting it.
package guides

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
)

// Dir is the coding library in the vault, the one folder outside
// 04_Projects the service reads.
const Dir = "06_Reference/coding"

// ErrTooLarge is a guide or a set of prompt files over the run's caps.
var ErrTooLarge = errors.New("over the cap")

var repoRe = regexp.MustCompile(`^([A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?)/([A-Za-z0-9_.-]{1,100})$`)

// LocalFolder is a repository's prompt-file folder name: owner--name.
func LocalFolder(repo string) (string, error) {
	m := repoRe.FindStringSubmatch(repo)
	if m == nil || strings.Contains(repo, "..") || strings.HasSuffix(repo, ".git") || strings.HasPrefix(m[2], ".") {
		return "", errors.New("not an owner/name repository")
	}
	return m[1] + "--" + m[2], nil
}

// Overall is the operator's overall guide, or nil when there is none (or
// it is empty).
func Overall(root string) (*sandbox.File, error) {
	text, found, err := readRegular(filepath.Join(root, Dir, "CLAUDE.md"), sandbox.MaxGuide)
	switch {
	case errors.Is(err, ErrTooLarge):
		return nil, fmt.Errorf("the overall guide is over %d KB: %w", sandbox.MaxGuide>>10, ErrTooLarge)
	case err != nil:
		return nil, fmt.Errorf("the overall guide: %w", err)
	case !found || strings.TrimSpace(text) == "":
		return nil, nil
	}
	return &sandbox.File{Name: sandbox.GuideOverall, Text: text}, nil
}

// Local is a repository's prompt files, sorted by name. Entries that
// aren't a plain .md or .txt name, folders and links are left out; more
// files or bytes than a run takes is an error.
func Local(root, repo string) ([]sandbox.File, error) {
	folder, err := LocalFolder(repo)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, Dir, "local", folder)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("prompt files: %w", err)
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && sandbox.ValidLocalName(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) > sandbox.MaxLocalFiles {
		return nil, fmt.Errorf("prompt files: %d files, at most %d: %w", len(names), sandbox.MaxLocalFiles, ErrTooLarge)
	}
	var out []sandbox.File
	total := 0
	for _, name := range names {
		text, found, err := readRegular(filepath.Join(dir, name), sandbox.MaxLocal-total)
		if errors.Is(err, ErrTooLarge) {
			return nil, fmt.Errorf("prompt files: over %d KB together: %w", sandbox.MaxLocal>>10, ErrTooLarge)
		}
		if err != nil {
			return nil, fmt.Errorf("prompt files: %s: %w", name, err)
		}
		if !found {
			continue
		}
		total += len(text)
		out = append(out, sandbox.File{Name: name, Text: text})
	}
	return out, nil
}

// readRegular reads a regular file of at most max bytes; a missing file
// is not found, a link or anything else is an error.
func readRegular(path string, max int) (string, bool, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !st.Mode().IsRegular() {
		return "", false, errors.New("not a regular file")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return "", false, err
	}
	if len(b) > max {
		return "", false, ErrTooLarge
	}
	return string(b), true, nil
}
