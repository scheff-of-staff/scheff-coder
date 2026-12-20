package projects

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
)

// Record is one repository the service created, with how far its
// creation got. A record is written before the repository is made, so a
// repository is never left unowned; it joins the allowlist (Repos) only
// once Complete.
type Record struct {
	Name      string   `json:"name"`
	URL       string   `json:"url,omitempty"`
	Base      string   `json:"base"`
	Stack     string   `json:"stack"`
	Check     []string `json:"check"`
	Allow     []string `json:"allow,omitempty"`
	CreatedAt string   `json:"created_at"`
	Files     []string `json:"files,omitempty"`
	Protected bool     `json:"protected"`
	Complete  bool     `json:"complete"`
}

func (r Record) has(path string) bool {
	for _, f := range r.Files {
		if f == path {
			return true
		}
	}
	return false
}

// Store is repos.json on the service's data volume: the allowlist's
// second source. It holds repositories of one owner, the new-project
// organisation; a record of another owner is kept but never listed.
type Store struct {
	path  string
	owner string
	mu    sync.Mutex
	recs  []Record
}

type storeFile struct {
	Repos []Record `json:"repos"`
}

// Open reads path, or starts empty when there is no file yet. A file
// that doesn't parse is an error: a corrupt list must not pass quietly.
func Open(path, owner string) (*Store, error) {
	s := &Store{path: path, owner: owner}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, err
	}
	var f storeFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, r := range f.Repos {
		if !config.RepoRe.MatchString(r.Name) || !config.ValidBranch(r.Base) || len(r.Check) == 0 {
			return nil, fmt.Errorf("%s: record %q is not a repository with a base and a check", path, r.Name)
		}
	}
	s.recs = f.Repos
	return s, nil
}

// Owner is the organisation the store serves.
func (s *Store) Owner() string { return s.owner }

func ownerOf(name string) string {
	owner, _, _ := strings.Cut(name, "/")
	return owner
}

// Get finds a record by owner/name.
func (s *Store) Get(name string) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.recs {
		if r.Name == name {
			return r, true
		}
	}
	return Record{}, false
}

// Put adds or replaces a record and writes the file atomically.
func (s *Store) Put(rec Record) error {
	switch {
	case !config.RepoRe.MatchString(rec.Name):
		return errors.New("repos.json: not owner/name")
	case !strings.EqualFold(ownerOf(rec.Name), s.owner):
		return fmt.Errorf("repos.json: %s is not in %s, the new-project owner", rec.Name, s.owner)
	case !config.ValidBranch(rec.Base) || len(rec.Check) == 0:
		return errors.New("repos.json: a record needs a base and a check")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	replaced := false
	for i, r := range s.recs {
		if r.Name == rec.Name {
			s.recs[i], replaced = rec, true
		}
	}
	if !replaced {
		s.recs = append(s.recs, rec)
	}
	return s.write()
}

func (s *Store) write() error {
	b, err := json.MarshalIndent(storeFile{Repos: s.recs}, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(s.path), "."+filepath.Base(s.path)+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Records copies every record, complete or not.
func (s *Store) Records() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Record, len(s.recs))
	copy(out, s.recs)
	return out
}

// Repos is what the allowlist sees: the complete records of the owner.
func (s *Store) Repos() []config.Repo {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []config.Repo
	for _, r := range s.recs {
		if r.Complete && strings.EqualFold(ownerOf(r.Name), s.owner) {
			out = append(out, config.Repo{Name: r.Name, Base: r.Base, Check: append([]string(nil), r.Check...), Allow: append([]string(nil), r.Allow...)})
		}
	}
	return out
}
