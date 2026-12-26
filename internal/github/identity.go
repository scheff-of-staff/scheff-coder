package github

import (
	"context"
	"errors"
	"net/http"
	"strconv"
)

// AppInfo is what GET /app says about the App whose JWT asks: the one
// call that proves an id and a key belong together.
type AppInfo struct {
	ID    int64  `json:"id"`
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	Owner struct {
		Login string `json:"login"`
		Type  string `json:"type"` // Organization | User
	} `json:"owner"`
	Permissions map[string]string `json:"permissions"`
	HTMLURL     string            `json:"html_url"`
}

// SettingsURL is where the App's keys are made and revoked: GitHub's
// settings page for it, under the organisation or the account.
func (i AppInfo) SettingsURL() string {
	if i.Slug == "" || i.Owner.Login == "" {
		return ""
	}
	if i.Owner.Type == "Organization" {
		return "https://github.com/organizations/" + i.Owner.Login + "/settings/apps/" + i.Slug
	}
	return "https://github.com/settings/apps/" + i.Slug
}

// InstallationInfo is GET /app/installations/{id}: where the App is
// installed and with what.
type InstallationInfo struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
	RepositorySelection string            `json:"repository_selection"` // all | selected
	Permissions         map[string]string `json:"permissions"`
}

// SettingsURL is where the installation's repositories are chosen:
// GitHub's page for it, under the organisation or the account it is on.
func (i InstallationInfo) SettingsURL() string {
	if i.ID == 0 {
		return ""
	}
	id := strconv.FormatInt(i.ID, 10)
	if i.Account.Type != "Organization" {
		return "https://github.com/settings/installations/" + id
	}
	if i.Account.Login == "" {
		return ""
	}
	return "https://github.com/organizations/" + i.Account.Login + "/settings/installations/" + id
}

// Identity asks GitHub who the App is, with its JWT.
func (a *App) Identity(ctx context.Context) (AppInfo, error) {
	jwt, err := a.JWT()
	if err != nil {
		return AppInfo{}, err
	}
	var out AppInfo
	if err := a.do(ctx, "Bearer "+jwt, http.MethodGet, "/app", nil, &out, []string{jwt}); err != nil {
		return AppInfo{}, err
	}
	return out, nil
}

// Installation reads one installation of the App, by id.
func (a *App) Installation(ctx context.Context, id string) (InstallationInfo, error) {
	if !idRe.MatchString(id) {
		return InstallationInfo{}, errors.New("github app: an installation id is digits")
	}
	jwt, err := a.JWT()
	if err != nil {
		return InstallationInfo{}, err
	}
	var out InstallationInfo
	if err := a.do(ctx, "Bearer "+jwt, http.MethodGet, "/app/installations/"+id, nil, &out, []string{jwt}); err != nil {
		return InstallationInfo{}, err
	}
	return out, nil
}
