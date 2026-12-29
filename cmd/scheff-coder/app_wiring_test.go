package main

import (
	"crypto/rand"
	"crypto/rsa"
	"path/filepath"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/github"
	"github.com/scheff-of-staff/scheff-coder/internal/projects"
)

// No maker App in the deploy: with a seal, a data folder and the
// organisation new projects go to, the dashboard can make one, so the
// service builds the creator with no App yet and new projects wait for
// it. Missing any of the three, it is not configured, as before.
func TestBuildCreator_NoMakerAppYetCanBeMadeOnTheDashboard(t *testing.T) {
	store, err := projects.Open(filepath.Join(t.TempDir(), "repos.json"), "my-org")
	if err != nil {
		t.Fatal(err)
	}
	coding := &github.App{ID: "4242", InstallationID: "11"}
	cfg := &config.Config{NewRepoOwner: "my-org"}
	for _, name := range []string{"CODER_MAKER_APP_ID", "CODER_MAKER_INSTALLATION_ID", "CODER_MAKER_APP_KEY", "CODER_MAKER_APP_KEY_FILE"} {
		t.Setenv(name, "")
	}
	t.Setenv("CODER_MAKER_KEY_SEAL", testSeal)
	creator, off := buildCreator(cfg, store, coding, quiet())
	if creator == nil || off != "" || creator.Maker.Owner != "my-org" || creator.Maker.App.HasKey() {
		t.Fatalf("an App to make: %v %q", creator, off)
	}
	if id, inst := creator.Maker.App.IDs(); id != "" || inst != "" {
		t.Fatalf("an App already: %s %s", id, inst)
	}

	t.Setenv("CODER_MAKER_KEY_SEAL", "")
	if c, off := buildCreator(cfg, store, coding, quiet()); c != nil || off != "the maker App is not configured" {
		t.Fatalf("no seal: %v %q", c, off)
	}
	t.Setenv("CODER_MAKER_KEY_SEAL", testSeal)
	if c, off := buildCreator(cfg, nil, coding, quiet()); c != nil || off != "the maker App is not configured" {
		t.Fatalf("no data folder: %v %q", c, off)
	}
	if c, off := buildCreator(&config.Config{}, store, coding, quiet()); c != nil || off != "the maker App is not configured" {
		t.Fatalf("no owner: %v %q", c, off)
	}
}

// The keeper knows the deploy's App, to go back to; the organisation an
// App made on the dashboard must be on; and the coding App, which the
// maker must never be.
func TestBuildKeeper_KnowsTheDeploysAppTheOwnerAndTheCodingApp(t *testing.T) {
	deploy, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODER_DATA", t.TempDir())
	t.Setenv("CODER_MAKER_KEY_SEAL", testSeal)
	t.Setenv("CODER_GITHUB_APP_ID", "4242")
	t.Setenv("CODER_MAKER_APP_ID", "9")
	t.Setenv("CODER_MAKER_INSTALLATION_ID", "99")
	app := &github.App{ID: "9", InstallationID: "99", Key: deploy}
	k := buildKeeper(&projects.Creator{Maker: &github.Maker{App: app, Owner: "my-org"}}, quiet())
	if k.Owner != "my-org" || k.CodingID != "4242" || k.DeployID != "9" || k.DeployInstallation != "99" {
		t.Fatalf("keeper: owner %q coding %q deploy %q/%q", k.Owner, k.CodingID, k.DeployID, k.DeployInstallation)
	}
	if st := k.Status(); st.AppWrites != "on" || st.AppSource != "deploy" || st.AppID != "9" || st.DeployApp != "9" {
		t.Fatalf("status: %+v", st)
	}

	// No maker App in the deploy: none to go back to.
	t.Setenv("CODER_MAKER_APP_ID", "")
	t.Setenv("CODER_MAKER_INSTALLATION_ID", "")
	k = buildKeeper(&projects.Creator{Maker: &github.Maker{App: &github.App{}, Owner: "my-org"}}, quiet())
	if k.DeployID != "" || k.DeployInstallation != "" || k.Status().AppSource != "" || k.Status().AppWrites != "on" {
		t.Fatalf("none: %+v", k.Status())
	}
}
