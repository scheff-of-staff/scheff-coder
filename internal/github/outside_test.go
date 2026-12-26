package github

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// GitHub answers a token request with a 422 when a repository it names
// is outside the App's installation. Its words are the only sign.
const outsideAnswer = `{"message":"There is at least one repository that does not exist or is not accessible to the parent installation.","documentation_url":"https://docs.github.com/rest/reference/apps#create-an-installation-access-token-for-an-app","status":"422"}`

func TestOutsideInstallation_IsGitHubs422ForARepositoryTheInstallationLacks(t *testing.T) {
	key, _ := testKey(t)
	srv, _ := fakeGitHub(t, 422, outsideAnswer)
	app := &App{ID: "7", InstallationID: "77", Key: key, BaseURL: srv.URL}
	for name, mint := range map[string]func(context.Context, string) (Token, error){"read": app.ReadToken, "write": app.InstallationToken} {
		_, err := mint(context.Background(), "my-org/garden-log")
		if err == nil || !OutsideInstallation(err) {
			t.Fatalf("%s token: err = %v", name, err)
		}
		if !OutsideInstallation(fmt.Errorf("github read token: %w", err)) {
			t.Errorf("%s token: a wrapped refusal is not recognised", name)
		}
	}
}

func TestOutsideInstallation_IsNoOtherRefusal(t *testing.T) {
	key, _ := testKey(t)
	for name, c := range map[string]struct {
		code   int
		answer string
	}{
		"another 422":                      {422, `{"message":"The permissions requested are not granted to this installation."}`},
		"not found":                        {404, `{"message":"Not Found"}`},
		"the same words on another status": {403, outsideAnswer},
	} {
		srv, _ := fakeGitHub(t, c.code, c.answer)
		app := &App{ID: "7", InstallationID: "77", Key: key, BaseURL: srv.URL}
		_, err := app.ReadToken(context.Background(), "my-org/garden-log")
		if err == nil {
			t.Fatalf("%s: a token came back", name)
		}
		if OutsideInstallation(err) {
			t.Errorf("%s: taken for a repository outside the installation: %v", name, err)
		}
	}
	if OutsideInstallation(nil) || OutsideInstallation(errors.New("github: something else")) || OutsideInstallation(ErrGitHub) {
		t.Error("an error that is no GitHub answer was taken for one")
	}
}

func TestInstallationInfo_SettingsURLIsTheInstallationsPage(t *testing.T) {
	org := InstallationInfo{ID: 77}
	org.Account.Login, org.Account.Type = "my-org", "Organization"
	if got := org.SettingsURL(); got != "https://github.com/organizations/my-org/settings/installations/77" {
		t.Errorf("an organisation's = %q", got)
	}
	user := InstallationInfo{ID: 78}
	user.Account.Login, user.Account.Type = "someone", "User"
	if got := user.SettingsURL(); got != "https://github.com/settings/installations/78" {
		t.Errorf("an account's = %q", got)
	}
	if got := (InstallationInfo{}).SettingsURL(); got != "" {
		t.Errorf("nothing known = %q", got)
	}
	nameless := InstallationInfo{ID: 79}
	nameless.Account.Type = "Organization"
	if got := nameless.SettingsURL(); got != "" {
		t.Errorf("an organisation without a name = %q", got)
	}
}
