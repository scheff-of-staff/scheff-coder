package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIdentityAndInstallation_AskWithTheJWT(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/app":
			_, _ = io.WriteString(w, `{"id":7,"slug":"scheff-maker","name":"Scheff maker","owner":{"login":"my-org","type":"Organization"},
				"permissions":{"administration":"write","contents":"write","metadata":"read"},"html_url":"https://github.com/apps/scheff-maker"}`)
		case "/app/installations/77":
			_, _ = io.WriteString(w, `{"id":77,"account":{"login":"my-org","type":"Organization"},"repository_selection":"all",
				"permissions":{"administration":"write","contents":"write","metadata":"read"}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	app := &App{ID: "7", InstallationID: "77", Key: key, BaseURL: srv.URL}
	info, err := app.Identity(context.Background())
	if err != nil || info.Slug != "scheff-maker" || info.Owner.Login != "my-org" || info.Permissions["administration"] != "write" {
		t.Fatalf("identity %+v %v", info, err)
	}
	if got := info.SettingsURL(); got != "https://github.com/organizations/my-org/settings/apps/scheff-maker" {
		t.Fatalf("settings url %q", got)
	}
	inst, err := app.Installation(context.Background(), "77")
	if err != nil || inst.Account.Login != "my-org" || inst.RepositorySelection != "all" {
		t.Fatalf("installation %+v %v", inst, err)
	}
	for _, a := range auths {
		parts := strings.SplitN(a, " ", 3)
		if len(parts) != 3 || !strings.HasPrefix(parts[2], "Bearer ") || strings.Count(parts[2], ".") != 2 {
			t.Fatalf("not a JWT: %q", a)
		}
	}
	if _, err := app.Installation(context.Background(), "77; rm"); err == nil {
		t.Fatal("a bad id went through")
	}
	// A user-owned App's settings live under the account.
	info.Owner.Type = "User"
	if got := info.SettingsURL(); got != "https://github.com/settings/apps/scheff-maker" {
		t.Fatalf("user settings url %q", got)
	}
	if (AppInfo{}).SettingsURL() != "" {
		t.Fatal("no slug, no url")
	}
	// GitHub refusing the key is ErrGitHub with the status.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"message":"A JSON web token could not be decoded"}`)
	}))
	defer srv2.Close()
	app.BaseURL = srv2.URL
	if _, err := app.Identity(context.Background()); !errors.Is(err, ErrGitHub) || !strings.Contains(err.Error(), "401") {
		t.Fatalf("refused: %v", err)
	}
}
