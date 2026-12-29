package github

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
)

// The maker App can be made from the dashboard with GitHub's App
// manifest flow: the dashboard's page posts MakerManifest to GitHub's
// new-App form, GitHub makes the App and sends the operator back with a
// code, and Convert trades the code for the App and its private key. The
// key goes from GitHub to the service; it is never on a page, in a
// browser or on the controller.

// makerPermissions is what the maker App asks for: creating a
// repository and its branch rule (administration), its first commit
// (contents), and reading it (metadata). Nothing else.
var makerPermissions = map[string]string{"administration": "write", "contents": "write", "metadata": "read"}

// MakerPermissions is a copy of the maker App's permissions, so a caller
// can check an App against them without changing them.
func MakerPermissions() map[string]string { return maps.Clone(makerPermissions) }

// homepage is the App's page link, and the hook URL GitHub requires
// even with the hook off.
const homepage = "https://github.com/scheff-of-staff/scheff-coder"

// MakerManifest is the manifest GitHub's new-App form takes for the
// maker App: private to its owner, no webhook, no events, no user
// sign-in and no setup URL (the service finds the installation itself).
// redirectURL is where GitHub sends the operator back with the code. It
// asks for what `make coder-maker-app` asks for.
func MakerManifest(name, redirectURL string) map[string]any {
	return map[string]any{
		"name":                name,
		"url":                 homepage,
		"description":         "Scheff of Staff's coding agent, the maker: creates a new project's repository and protects its main branch.",
		"public":              false,
		"hook_attributes":     map[string]any{"url": homepage, "active": false},
		"redirect_url":        redirectURL,
		"default_permissions": MakerPermissions(),
		"default_events":      []string{},
	}
}

// CodeRe is the shape of a manifest code: it goes into a URL path, so
// nothing that could leave it.
var CodeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

// slugRe is an App's slug as GitHub makes it.
var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)

// Conversion is the App GitHub made from a manifest: who it is, where it
// lives, what it may do, and its private key. The client secret and the
// webhook secret in the same answer are never read.
type Conversion struct {
	ID    int64  `json:"id"`
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	Owner struct {
		Login string `json:"login"`
		Type  string `json:"type"` // Organization | User
	} `json:"owner"`
	Permissions map[string]string `json:"permissions"`
	Events      []string          `json:"events"`
	HTMLURL     string            `json:"html_url"`
	PEM         string            `json:"pem"`
}

// String names the App and never shows its key.
func (c Conversion) String() string {
	return fmt.Sprintf("App %d %s on %s", c.ID, c.Slug, c.Owner.Login)
}

// Format is String for every verb (%v, %+v, %#v), so no format prints
// the key.
func (c Conversion) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, c.String()) }

// Convert trades a manifest code for the App GitHub made and its key.
// The code is the credential: no JWT is sent. GitHub takes a code once,
// within an hour of making the App. The code never reaches an error.
func (a *App) Convert(ctx context.Context, code string) (Conversion, error) {
	if !CodeRe.MatchString(code) {
		return Conversion{}, errors.New("github app manifest: not a code")
	}
	var out Conversion
	err := a.doShown(ctx, "", http.MethodPost, "/app-manifests/"+code+"/conversions", "/app-manifests/[code]/conversions", nil, &out, []string{code})
	if err != nil {
		return Conversion{}, err
	}
	if out.ID <= 0 || !slugRe.MatchString(out.Slug) || out.PEM == "" {
		return Conversion{}, fmt.Errorf("%w: the conversion answered without the App or its key", ErrGitHub)
	}
	return out, nil
}

// IsNotFound reports whether err is GitHub answering 404: a code that
// was used already or is too old, or an App not installed on an owner.
func IsNotFound(err error) bool { return notFound(err) }

// OrgInstallation is the App's installation on organisation org, asked
// as the App: 404 (IsNotFound) until it is installed there.
func (a *App) OrgInstallation(ctx context.Context, org string) (InstallationInfo, error) {
	if !ownerRe.MatchString(org) {
		return InstallationInfo{}, errors.New("github app: not an organisation name")
	}
	jwt, err := a.JWT()
	if err != nil {
		return InstallationInfo{}, err
	}
	var out InstallationInfo
	if err := a.do(ctx, "Bearer "+jwt, http.MethodGet, "/orgs/"+org+"/installation", nil, &out, []string{jwt}); err != nil {
		return InstallationInfo{}, err
	}
	if out.ID <= 0 {
		return InstallationInfo{}, fmt.Errorf("%w: the installation answered without an id", ErrGitHub)
	}
	return out, nil
}

// IdentityAs is Identity asked as App id with key, which need not be the
// App in use: whether the deploy's key is still the deploy's App's, once
// the dashboard's App is the one in use. The App is untouched.
func (a *App) IdentityAs(ctx context.Context, id string, key *rsa.PrivateKey) (AppInfo, error) {
	if !idRe.MatchString(id) {
		return AppInfo{}, errors.New("github app: an App id is digits")
	}
	jwt, err := a.jwtFor(id, key)
	if err != nil {
		return AppInfo{}, err
	}
	var out AppInfo
	if err := a.do(ctx, "Bearer "+jwt, http.MethodGet, "/app", nil, &out, []string{jwt}); err != nil {
		return AppInfo{}, err
	}
	return out, nil
}

// InstallURL is GitHub's page for installing the App with slug, or "".
func InstallURL(slug string) string {
	if !slugRe.MatchString(slug) {
		return ""
	}
	return "https://github.com/apps/" + slug + "/installations/new"
}

// AppSettingsURL is GitHub's settings page for an App: under the
// organisation, or under the account for an App a person owns. "" for
// a login or a slug that isn't one.
func AppSettingsURL(login, ownerType, slug string) string {
	if !ownerRe.MatchString(login) || !slugRe.MatchString(slug) {
		return ""
	}
	if ownerType == "Organization" {
		return "https://github.com/organizations/" + login + "/settings/apps/" + slug
	}
	return "https://github.com/settings/apps/" + slug
}

// NewAppURL is GitHub's new-App form for organisation owner, which takes
// a manifest. "" for an owner that isn't one.
func NewAppURL(owner string) string {
	if !ownerRe.MatchString(owner) {
		return ""
	}
	return "https://github.com/organizations/" + owner + "/settings/apps/new"
}
