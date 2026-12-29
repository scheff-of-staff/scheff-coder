package github

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Maker is the second GitHub App: it creates the operator's new projects
// (README "New project"). It is installed on one organisation, Owner, and
// used by one route of the service. Every call mints a token with only
// the permission that step needs, limited to the one repository where it
// exists already (a repository being created can't be named yet). The
// routes it calls are pinned by a test in internal/projects; there is no
// delete anywhere, by design.
type Maker struct {
	App   *App
	Owner string
}

// Protection is the rule a new project's base branch gets: a pull
// request to change it, administrators included, no force push, no
// deletion. The same rule `make coder-repo` sets.
var Protection = map[string]any{
	"required_status_checks":        nil,
	"enforce_admins":                true,
	"required_pull_request_reviews": map[string]any{"required_approving_review_count": 0},
	"restrictions":                  nil,
	"allow_force_pushes":            false,
	"allow_deletions":               false,
}

// Made is a created repository: its page and its default branch.
type Made struct {
	URL           string
	DefaultBranch string
}

var (
	// NameRe is a new project's name: lower case, digits and hyphens,
	// starting with a letter or digit. Narrower than GitHub allows, so it
	// is also a slug, a folder name and a URL path.
	NameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)
	pathRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*$`)
)

func (m *Maker) check(name, branch string) error {
	switch {
	case m == nil || m.App == nil:
		return errors.New("github maker: not configured")
	case !ownerRe.MatchString(m.Owner):
		return errors.New("github maker: owner must be set")
	case !NameRe.MatchString(name):
		return errors.New("github maker: a project name is lower-case letters, digits and hyphens")
	case branch != "" && (!branchRe.MatchString(branch) || strings.Contains(branch, "..")):
		return errors.New("github maker: branch is not a branch name")
	}
	return nil
}

var branchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)

func (m *Maker) repoPath(name string) string { return "/repos/" + m.Owner + "/" + name }

func (m *Maker) token(ctx context.Context, name string, perms map[string]string) (Token, error) {
	var repos []string
	if name != "" {
		repos = []string{name}
	}
	_, inst := m.App.IDs()
	return m.App.mint(ctx, inst, repos, perms)
}

func notFound(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.code == http.StatusNotFound
}

// RepoExists says whether Owner has a repository called name. The token
// reads metadata only and can't be limited to a repository that may not
// exist.
func (m *Maker) RepoExists(ctx context.Context, name string) (bool, error) {
	if err := m.check(name, ""); err != nil {
		return false, err
	}
	tok, err := m.token(ctx, "", map[string]string{"metadata": "read"})
	if err != nil {
		return false, err
	}
	err = m.App.do(ctx, "Bearer "+tok.Value, http.MethodGet, m.repoPath(name), nil, nil, []string{tok.Value})
	switch {
	case notFound(err):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// CreateRepo makes Owner/name: private, empty, no wiki or projects,
// branches deleted after merge. Administration, the one permission that
// creates, on a token that lives an hour and is used for this call only.
func (m *Maker) CreateRepo(ctx context.Context, name, description string) (Made, error) {
	if err := m.check(name, ""); err != nil {
		return Made{}, err
	}
	tok, err := m.token(ctx, "", map[string]string{"administration": "write"})
	if err != nil {
		return Made{}, err
	}
	body := map[string]any{"name": name, "description": description, "private": true, "auto_init": false,
		"has_issues": true, "has_projects": false, "has_wiki": false, "delete_branch_on_merge": true}
	var out struct {
		URL           string `json:"html_url"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := m.App.do(ctx, "Bearer "+tok.Value, http.MethodPost, "/orgs/"+m.Owner+"/repos", body, &out, []string{tok.Value}); err != nil {
		return Made{}, err
	}
	if out.URL == "" {
		return Made{}, fmt.Errorf("%w: repos answered without a page", ErrGitHub)
	}
	if out.DefaultBranch == "" {
		out.DefaultBranch = "main"
	}
	return Made{URL: out.URL, DefaultBranch: out.DefaultBranch}, nil
}

// FileExists says whether path is in Owner/name on branch.
func (m *Maker) FileExists(ctx context.Context, name, branch, path string) (bool, error) {
	if err := m.check(name, branch); err != nil {
		return false, err
	}
	if !pathRe.MatchString(path) || strings.Contains(path, "..") {
		return false, errors.New("github maker: not a file path")
	}
	tok, err := m.token(ctx, name, map[string]string{"contents": "read"})
	if err != nil {
		return false, err
	}
	err = m.App.do(ctx, "Bearer "+tok.Value, http.MethodGet, m.repoPath(name)+"/contents/"+path+"?ref="+url.QueryEscape(branch), nil, nil, []string{tok.Value})
	switch {
	case notFound(err):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// PutFile writes path on branch as one commit with message; on an empty
// repository the first file starts the branch.
func (m *Maker) PutFile(ctx context.Context, name, branch, path, message string, content []byte) error {
	if err := m.check(name, branch); err != nil {
		return err
	}
	if !pathRe.MatchString(path) || strings.Contains(path, "..") {
		return errors.New("github maker: not a file path")
	}
	if strings.TrimSpace(message) == "" {
		return errors.New("github maker: a commit message is required")
	}
	tok, err := m.token(ctx, name, map[string]string{"contents": "write"})
	if err != nil {
		return err
	}
	body := map[string]any{"message": message, "content": base64.StdEncoding.EncodeToString(content), "branch": branch}
	return m.App.do(ctx, "Bearer "+tok.Value, http.MethodPut, m.repoPath(name)+"/contents/"+path, body, nil, []string{tok.Value})
}

// Protected says whether branch in Owner/name has a protection rule.
func (m *Maker) Protected(ctx context.Context, name, branch string) (bool, error) {
	if err := m.check(name, branch); err != nil {
		return false, err
	}
	tok, err := m.token(ctx, name, map[string]string{"administration": "read"})
	if err != nil {
		return false, err
	}
	err = m.App.do(ctx, "Bearer "+tok.Value, http.MethodGet, m.repoPath(name)+"/branches/"+branch+"/protection", nil, nil, []string{tok.Value})
	switch {
	case notFound(err):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// Protect puts Protection on branch in Owner/name.
func (m *Maker) Protect(ctx context.Context, name, branch string) error {
	if err := m.check(name, branch); err != nil {
		return err
	}
	tok, err := m.token(ctx, name, map[string]string{"administration": "write"})
	if err != nil {
		return err
	}
	return m.App.do(ctx, "Bearer "+tok.Value, http.MethodPut, m.repoPath(name)+"/branches/"+branch+"/protection", Protection, nil, []string{tok.Value})
}
