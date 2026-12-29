// Package github speaks to GitHub as the coding agent's GitHub App:
// installation tokens scoped to one repository and alive for an hour (one
// that only reads, for the service's clones; one that writes, for a
// push), and a draft pull request at the end of a run. The App's private
// key never leaves the service; tokens are not stored and never reach the
// sandbox.
package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ErrGitHub wraps every answer that is not what was asked for.
var ErrGitHub = errors.New("github")

// App is the GitHub App, installed on each owner (organisation or
// account) whose repositories the agent works on.
type App struct {
	ID string
	// Installations maps an owner, lower case, to the App's installation
	// on it (ParseInstallations); InstallationID serves an owner not in
	// it, and may be empty.
	Installations  map[string]string
	InstallationID string
	// Key is the key the App signs with. Once the App is in use, change
	// ID, InstallationID and Key only with SetApp, SetInstallation and
	// SetKey, and read them with IDs and CurrentKey: the maker App can be
	// replaced from the dashboard, key and all, while a new project is
	// being made.
	Key       *rsa.PrivateKey
	BaseURL   string // https://api.github.com unless a test says otherwise
	HTTP      *http.Client
	Now       func() time.Time
	UserAgent string

	mu sync.RWMutex // guards ID, InstallationID and Key
}

// SetKey replaces the key the App signs with: every JWT from now on is
// signed with k. nil leaves the App without one.
func (a *App) SetKey(k *rsa.PrivateKey) {
	a.mu.Lock()
	a.Key = k
	a.mu.Unlock()
}

// SetApp makes the App another one: its id, its installation ("" until
// it is found) and its key change together, so no token is ever one
// App's id signed with the other's key.
func (a *App) SetApp(id, installation string, k *rsa.PrivateKey) {
	a.mu.Lock()
	a.ID, a.InstallationID, a.Key = id, installation, k
	a.mu.Unlock()
}

// SetInstallation records the installation the App's tokens come from.
func (a *App) SetInstallation(id string) {
	a.mu.Lock()
	a.InstallationID = id
	a.mu.Unlock()
}

// IDs is the App's id and its installation now.
func (a *App) IDs() (id, installation string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.ID, a.InstallationID
}

// CurrentKey is the key the App signs with now, or nil.
func (a *App) CurrentKey() *rsa.PrivateKey {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.Key
}

// HasKey says whether the App has a key to sign with.
func (a *App) HasKey() bool { return a.CurrentKey() != nil }

// Token is an installation token.
type Token struct {
	Value     string
	ExpiresAt time.Time
}

// PullRequest is what the service opens: always a draft, always from a
// branch of the agent's own.
type PullRequest struct {
	Title string
	Head  string
	Base  string
	Body  string
}

// Created is the opened pull request. Draft is false where the
// repository has no draft pull requests and it opened as an ordinary one.
type Created struct {
	Number int
	URL    string
	Draft  bool
}

var (
	repoRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_.-]{1,100}$`)
	ownerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
	idRe    = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// ParseInstallations reads CODER_GITHUB_INSTALLATIONS: owner=id pairs,
// comma-separated, an owner at most once (GitHub owners ignore case).
func ParseInstallations(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, pair := range strings.Split(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		owner, id, ok := strings.Cut(pair, "=")
		owner, id = strings.TrimSpace(owner), strings.TrimSpace(id)
		switch {
		case !ok || !ownerRe.MatchString(owner):
			return nil, fmt.Errorf("github installations: %q is not owner=id", pair)
		case !idRe.MatchString(id):
			return nil, fmt.Errorf("github installations: %s: the installation id is a number", owner)
		}
		key := strings.ToLower(owner)
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("github installations: %s listed twice", owner)
		}
		out[key] = id
	}
	return out, nil
}

// InstallationFor is the installation serving repo's owner, or an error
// that names the owner and how to add one.
func (a *App) InstallationFor(repo string) (string, error) {
	owner, _, _ := strings.Cut(repo, "/")
	if id := a.Installations[strings.ToLower(owner)]; id != "" {
		return id, nil
	}
	if _, inst := a.IDs(); inst != "" {
		return inst, nil
	}
	return "", fmt.Errorf("github app: no installation for %s: install the App there and add %s=<installation id> to CODER_GITHUB_INSTALLATIONS", owner, owner)
}

// ParseKey reads the App's private key as a secrets store may deliver it:
// PEM (PKCS#1 or PKCS#8), the same with the line breaks written as "\n",
// or the PEM base64-encoded as one line.
func ParseKey(text string) (*rsa.PrivateKey, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("github app key: empty")
	}
	if !strings.Contains(text, "-----BEGIN") {
		raw, err := base64.StdEncoding.DecodeString(text)
		if err != nil {
			return nil, errors.New("github app key: neither PEM nor base64 PEM")
		}
		text = string(raw)
	}
	text = strings.ReplaceAll(text, `\n`, "\n")
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, errors.New("github app key: no PEM block")
	}
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("github app key: %w", err)
		}
		return key, nil
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("github app key: %w", err)
		}
		key, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("github app key: not an RSA key")
		}
		return key, nil
	}
	return nil, fmt.Errorf("github app key: unexpected PEM block %q", block.Type)
}

// JWT is the App's own token: RS256, issued by the App id, valid nine
// minutes, with a minute of clock slack. The id and the key are read
// together: SetApp changes both at once.
func (a *App) JWT() (string, error) {
	a.mu.RLock()
	id, key := a.ID, a.Key
	a.mu.RUnlock()
	return a.jwtFor(id, key)
}

// jwtWith is the App's JWT signed with key, which may not be the App's
// own: IdentityWith asks GitHub whether it is one of the App's keys.
func (a *App) jwtWith(key *rsa.PrivateKey) (string, error) {
	id, _ := a.IDs()
	return a.jwtFor(id, key)
}

// jwtFor is a JWT issued by App id, signed with key.
func (a *App) jwtFor(id string, key *rsa.PrivateKey) (string, error) {
	if key == nil || id == "" {
		return "", errors.New("github app: id and key are required")
	}
	now := a.now()
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{"iss": id, "iat": now.Unix() - 60, "exp": now.Unix() + 9*60})
	signing := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// InstallationToken mints a token for one repository with the three
// permissions a push needs: contents and pull requests to write, metadata
// to read.
func (a *App) InstallationToken(ctx context.Context, repo string) (Token, error) {
	return a.token(ctx, repo, map[string]string{"contents": "write", "pull_requests": "write", "metadata": "read"})
}

// ReadToken mints a token that can only read one repository: the
// service's clones (the source it hands the sandbox, and the clone it
// applies the sandbox's bundle to), which a private repository needs.
func (a *App) ReadToken(ctx context.Context, repo string) (Token, error) {
	return a.token(ctx, repo, map[string]string{"contents": "read", "metadata": "read"})
}

func (a *App) token(ctx context.Context, repo string, perms map[string]string) (Token, error) {
	if !repoRe.MatchString(repo) {
		return Token{}, errors.New("github: repository must be owner/name")
	}
	inst, err := a.InstallationFor(repo)
	if err != nil {
		return Token{}, err
	}
	_, name, _ := strings.Cut(repo, "/")
	return a.mint(ctx, inst, []string{name}, perms)
}

// mint asks installation inst for a token with perms, limited to repos
// (names without the owner) when given; a token for a repository that
// doesn't exist yet can't be limited.
func (a *App) mint(ctx context.Context, inst string, repos []string, perms map[string]string) (Token, error) {
	if inst == "" {
		return Token{}, errors.New("github app: an installation is required")
	}
	jwt, err := a.JWT()
	if err != nil {
		return Token{}, err
	}
	body := map[string]any{"permissions": perms}
	if len(repos) > 0 {
		body["repositories"] = repos
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := a.do(ctx, "Bearer "+jwt, http.MethodPost, "/app/installations/"+inst+"/access_tokens", body, &out, nil); err != nil {
		return Token{}, err
	}
	if out.Token == "" {
		return Token{}, fmt.Errorf("%w: access_tokens answered without a token", ErrGitHub)
	}
	return Token{Value: out.Token, ExpiresAt: out.ExpiresAt}, nil
}

// CreateDraftPR opens a draft pull request from a coder/ branch. Where
// the repository has no draft pull requests (GitHub refuses the draft
// with a 422 that says so), it opens an ordinary one and Created.Draft
// says so; any other refusal is an error.
func (a *App) CreateDraftPR(ctx context.Context, token, repo string, pr PullRequest) (Created, error) {
	if !repoRe.MatchString(repo) {
		return Created{}, errors.New("github: repository must be owner/name")
	}
	if !strings.HasPrefix(pr.Head, "coder/") {
		return Created{}, errors.New("github: a pull request comes from a coder/ branch only")
	}
	if token == "" || pr.Title == "" || pr.Base == "" {
		return Created{}, errors.New("github: token, title and base are required")
	}
	body := map[string]any{"title": pr.Title, "head": pr.Head, "base": pr.Base, "body": pr.Body, "draft": true}
	var out struct {
		Number int    `json:"number"`
		URL    string `json:"html_url"`
	}
	draft := true
	err := a.do(ctx, "Bearer "+token, http.MethodPost, "/repos/"+repo+"/pulls", body, &out, []string{token})
	var se *statusError
	if errors.As(err, &se) && se.code == http.StatusUnprocessableEntity && strings.Contains(strings.ToLower(se.answer), "draft pull requests are not supported") {
		body["draft"], draft = false, false
		err = a.do(ctx, "Bearer "+token, http.MethodPost, "/repos/"+repo+"/pulls", body, &out, []string{token})
	}
	if err != nil {
		return Created{}, err
	}
	if out.Number == 0 {
		return Created{}, fmt.Errorf("%w: pulls answered without a number", ErrGitHub)
	}
	return Created{Number: out.Number, URL: out.URL, Draft: draft}, nil
}

// statusError is an answer outside 2xx: its code and its text (scrubbed,
// cut short) for the message, and the whole text for a caller that must
// tell refusals apart.
type statusError struct {
	method, path string
	code         int
	answer       string
	shown        string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s: %s %s answered %d: %s", ErrGitHub, e.method, e.path, e.code, e.shown)
}

func (e *statusError) Unwrap() error { return ErrGitHub }

// OutsideInstallation reports whether err is GitHub refusing a token
// because a repository it was asked for is outside the App's
// installation (or doesn't exist): a 422 that says so only in words. The
// usual cause is an installation on selected repositories that was never
// given this one.
func OutsideInstallation(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.code == http.StatusUnprocessableEntity &&
		strings.Contains(strings.ToLower(se.answer), "not accessible to the parent installation")
}

// Comment adds a comment to a pull request: a later run's summary on the
// thread's draft. The installation token's pull-requests permission
// covers it.
func (a *App) Comment(ctx context.Context, token, repo string, number int, body string) error {
	switch {
	case !repoRe.MatchString(repo):
		return errors.New("github: repository must be owner/name")
	case number <= 0:
		return errors.New("github: a pull request number is required")
	case token == "" || strings.TrimSpace(body) == "":
		return errors.New("github: token and body are required")
	}
	return a.do(ctx, "Bearer "+token, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", repo, number), map[string]any{"body": body}, nil, []string{token})
}

// AuthHeader is the http.extraheader value that lets git clone or push
// with an installation token, so the token travels in the environment,
// not on a command line, in a remote URL or in a clone's config.
func AuthHeader(token string) string {
	return "AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
}

func (a *App) do(ctx context.Context, auth, method, path string, body, out any, secrets []string) error {
	return a.doShown(ctx, auth, method, path, path, body, out, secrets)
}

// doShown is do with the path errors name: a path that carries a secret
// (a manifest code) is shown without it. An empty auth sends none.
func (a *App) doShown(ctx context.Context, auth, method, path, shown string, body, out any, secrets []string) error {
	var reader io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	base := a.BaseURL
	if base == "" {
		base = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, reader)
	if err != nil {
		return fmt.Errorf("%w: %s %s: %v", ErrGitHub, method, shown, scrub(err.Error(), secrets))
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	ua := a.UserAgent
	if ua == "" {
		ua = "scheff-coder"
	}
	req.Header.Set("User-Agent", ua)
	res, err := a.client().Do(req)
	if err != nil {
		return fmt.Errorf("%w: %s %s: %v", ErrGitHub, method, shown, scrub(err.Error(), secrets))
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return &statusError{method: method, path: shown, code: res.StatusCode, answer: string(answer), shown: scrub(cut(string(answer), 200), secrets)}
	}
	if out != nil {
		if err := json.Unmarshal(answer, out); err != nil {
			return fmt.Errorf("%w: %s %s answered with something other than JSON", ErrGitHub, method, shown)
		}
	}
	return nil
}

func (a *App) client() *http.Client {
	if a.HTTP != nil {
		return a.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// tokenRe spots GitHub's token shapes, so an answer that echoes one never
// reaches a log.
var tokenRe = regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9_]+|github_pat_[A-Za-z0-9_]+)\b`)

func scrub(s string, secrets []string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[token]")
		}
	}
	return tokenRe.ReplaceAllString(s, "[token]")
}

func cut(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
