package guides

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox"
)

// The writes here are the operator's, from the dashboard (the coder
// service is the vault writer the dashboard asks, as the reader writes
// interests.md): the overall guide and a repository's prompt files, and
// nothing else under 06_Reference.

// ErrChanged is a save whose previous hash no longer matches the file:
// someone changed it since the operator opened it.
var ErrChanged = errors.New("changed since it was read")

// NoFile is the previous hash of a file that doesn't exist yet.
const NoFile = "none"

// SHA is a text's SHA-256, hex.
func SHA(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// WriteOverall saves the overall guide. previous, when not empty, must be
// the SHA-256 of the guide as it is now, or NoFile when there is none. An
// empty (blank) text removes the guide.
func WriteOverall(root, text, previous string) error {
	if len(text) > sandbox.MaxGuide {
		return fmt.Errorf("the overall guide is over %d KB: %w", sandbox.MaxGuide>>10, ErrTooLarge)
	}
	if strings.ContainsRune(text, 0) {
		return errors.New("the overall guide contains a NUL byte")
	}
	dir, err := ensureDir(root, Dir)
	if err != nil {
		return err
	}
	return save(filepath.Join(dir, "CLAUDE.md"), text, previous, sandbox.MaxGuide)
}

// WriteLocal saves one prompt file for repo. The folder must stay within
// a run's caps with the file in it.
func WriteLocal(root, repo, name, text, previous string) error {
	folder, err := LocalFolder(repo)
	if err != nil {
		return err
	}
	if !sandbox.ValidLocalName(name) {
		return errors.New("a prompt file's name is a plain lower-case name ending in .md or .txt")
	}
	if strings.ContainsRune(text, 0) {
		return errors.New("the prompt file contains a NUL byte")
	}
	dir, err := ensureDir(root, filepath.Join(Dir, "local", folder))
	if err != nil {
		return err
	}
	others, err := Local(root, repo)
	if err != nil && !errors.Is(err, ErrTooLarge) {
		return err
	}
	count, total := 1, len(text)
	for _, f := range others {
		if f.Name != name {
			count++
			total += len(f.Text)
		}
	}
	switch {
	case count > sandbox.MaxLocalFiles:
		return fmt.Errorf("a repository has at most %d prompt files: %w", sandbox.MaxLocalFiles, ErrTooLarge)
	case total > sandbox.MaxLocal:
		return fmt.Errorf("a repository's prompt files are at most %d KB together: %w", sandbox.MaxLocal>>10, ErrTooLarge)
	}
	return save(filepath.Join(dir, name), text, previous, sandbox.MaxLocal)
}

// RemoveLocal deletes one prompt file; os.ErrNotExist when there is none.
func RemoveLocal(root, repo, name string) error {
	folder, err := LocalFolder(repo)
	if err != nil {
		return err
	}
	if !sandbox.ValidLocalName(name) {
		return errors.New("not a prompt file's name")
	}
	dir, err := ensureDir(root, filepath.Join(Dir, "local", folder))
	if err != nil {
		return err
	}
	p := filepath.Join(dir, name)
	st, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	return os.Remove(p)
}

// ensureDir makes rel under root, one folder at a time, refusing any part
// of it that exists and isn't a plain folder (a link above all).
func ensureDir(root, rel string) (string, error) {
	cur := root
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if err := os.Mkdir(cur, 0o755); err != nil {
				return "", err
			}
		case err != nil:
			return "", err
		case !st.IsDir():
			return "", fmt.Errorf("%s is not a plain folder", part)
		}
	}
	return cur, nil
}

// save writes text to path in place of what is there, if previous allows;
// blank text removes the file. Written beside and renamed, so a reader
// never sees half a file.
func save(path, text, previous string, max int) error {
	current, found, err := readRegular(path, max+1)
	if err != nil && !errors.Is(err, ErrTooLarge) {
		return err
	}
	if previous != "" {
		now := NoFile
		if found {
			now = SHA(current)
		}
		if previous != now {
			return ErrChanged
		}
	}
	if strings.TrimSpace(text) == "" {
		if found {
			return os.Remove(path)
		}
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".save-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op once renamed
	_, err = tmp.WriteString(text)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o644)
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
