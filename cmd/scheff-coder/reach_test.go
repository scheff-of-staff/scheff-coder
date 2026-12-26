package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/config"
	"github.com/scheff-of-staff/scheff-coder/internal/github"
	"github.com/scheff-of-staff/scheff-coder/internal/projects"
)

// The service's own wiring of a new project's reach check. Looking the
// owner up in the settings is not enough: an installation on selected
// repositories is found there too, and a project made under it fails at
// its first run. The check must ask GitHub.
func TestBuildCreator_ReachAsksGitHubAboutTheCodingAppsInstallation(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls []string
	selection := "selected"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/app/installations/55" {
			w.WriteHeader(404)
			return
		}
		_, _ = io.WriteString(w, `{"id":55,"account":{"login":"my-org","type":"Organization"},"repository_selection":"`+selection+`"}`)
	}))
	defer srv.Close()

	t.Setenv("CODER_MAKER_APP_ID", "9")
	t.Setenv("CODER_MAKER_INSTALLATION_ID", "99")
	t.Setenv("CODER_MAKER_APP_KEY", string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})))
	t.Setenv("CODER_MAKER_APP_KEY_FILE", "")
	store, err := projects.Open(filepath.Join(t.TempDir(), "repos.json"), "my-org")
	if err != nil {
		t.Fatal(err)
	}
	coding := &github.App{ID: "4242", InstallationID: "11", Installations: map[string]string{"my-org": "55"}, Key: key, BaseURL: srv.URL}
	creator, off := buildCreator(&config.Config{NewRepoOwner: "my-org"}, store, coding, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if creator == nil {
		t.Fatalf("new projects are off: %s", off)
	}

	err = creator.Reach("my-org")
	var re *projects.ReachError
	if !errors.As(err, &re) || !strings.Contains(re.Note, "selected repositories of my-org") {
		t.Fatalf("an installation on selected repositories passed the reach check: %v", err)
	}
	mu.Lock()
	selection = "all"
	mu.Unlock()
	if err := creator.Reach("my-org"); err != nil {
		t.Fatalf("an installation on all repositories: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 || calls[0] != "GET /app/installations/55" || calls[1] != calls[0] {
		t.Errorf("calls = %v, want one GET of the owner's installation per check", calls)
	}
}
