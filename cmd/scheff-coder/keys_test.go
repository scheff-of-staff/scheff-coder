package main

import (
	"crypto/rand"
	"crypto/rsa"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/github"
	"github.com/scheff-of-staff/scheff-coder/internal/projects"
)

var testSeal = strings.Repeat("seal-for-tests-", 4)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// With the App's ids from the deploy and no key there, new projects
// still get a creator when the dashboard can keep a key (a seal and a
// data folder): it waits, keyless, for one. Without the seal the
// service says what is missing, as before.
func TestBuildCreator_AKeyStillToComeFromTheDashboard(t *testing.T) {
	store, err := projects.Open(filepath.Join(t.TempDir(), "repos.json"), "my-org")
	if err != nil {
		t.Fatal(err)
	}
	coding := &github.App{ID: "4242", InstallationID: "11"}
	cfg := &config.Config{NewRepoOwner: "my-org"}
	t.Setenv("CODER_MAKER_APP_ID", "9")
	t.Setenv("CODER_MAKER_INSTALLATION_ID", "99")
	t.Setenv("CODER_MAKER_APP_KEY", "")
	t.Setenv("CODER_MAKER_APP_KEY_FILE", "")
	t.Setenv("CODER_MAKER_KEY_SEAL", "")
	if creator, off := buildCreator(cfg, store, coding, quiet()); creator != nil || off != "missing CODER_MAKER_APP_KEY (or CODER_MAKER_APP_KEY_FILE)" {
		t.Fatalf("no key and no seal: %v %q", creator, off)
	}

	t.Setenv("CODER_MAKER_KEY_SEAL", testSeal)
	creator, off := buildCreator(cfg, store, coding, quiet())
	if creator == nil || creator.Maker.App.ID != "9" || creator.Maker.App.InstallationID != "99" || creator.Maker.App.HasKey() {
		t.Fatalf("a key to come: %v %q", creator, off)
	}
	if c, off := buildCreator(cfg, nil, coding, quiet()); c != nil || off == "" {
		t.Fatalf("no data folder to keep a key in: %v %q", c, off)
	}

	// No maker App in the deploy, with a seal, a data folder and the
	// owner: one is still to make on the dashboard (0.9.0), so the
	// creator waits for it with no App and no key.
	t.Setenv("CODER_MAKER_APP_ID", "")
	t.Setenv("CODER_MAKER_INSTALLATION_ID", "")
	if c, off := buildCreator(cfg, store, coding, quiet()); c == nil || off != "" || c.Maker.App.HasKey() {
		t.Fatalf("a seal alone: %v %q", c, off)
	}
}

func TestBuildKeeper_KeepsKeysOnTheDataFolderWhenSealed(t *testing.T) {
	if buildKeeper(nil, quiet()) != nil {
		t.Fatal("a keeper with no maker App")
	}
	deploy, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	app := &github.App{ID: "9", InstallationID: "99", Key: deploy}
	creator := &projects.Creator{Maker: &github.Maker{App: app, Owner: "my-org"}}
	t.Setenv("CODER_DATA", t.TempDir())

	t.Setenv("CODER_MAKER_KEY_SEAL", testSeal)
	st := buildKeeper(creator, quiet()).Status()
	if st.Writes != "on" || st.Source != "deploy" || st.Deploy != github.Fingerprint(deploy) {
		t.Fatalf("sealed: %+v", st)
	}
	t.Setenv("CODER_MAKER_KEY_SEAL", "")
	if st := buildKeeper(creator, quiet()).Status(); !strings.HasPrefix(st.Writes, "off: CODER_MAKER_KEY_SEAL is not set") || st.Source != "deploy" {
		t.Fatalf("no seal: %+v", st)
	}
	t.Setenv("CODER_MAKER_KEY_SEAL", "too-short")
	if st := buildKeeper(creator, quiet()).Status(); !strings.HasPrefix(st.Writes, "off: ") || st.Source != "deploy" {
		t.Fatalf("a short seal: %+v", st)
	}
}
