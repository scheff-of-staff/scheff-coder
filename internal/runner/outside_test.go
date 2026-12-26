package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/sandbox/sandboxtest"
	"github.com/scheff-of-staff/scheff-coder/internal/vaultfs"
)

// A repository outside the coding App's installation: GitHub refuses the
// token with a 422 whose words mean little to the operator. The Log says
// what is wrong and what to do; GitHub's answer stays in the service's
// own log.

const (
	outsideAnswer = `{"message":"There is at least one repository that does not exist or is not accessible to the parent installation.","documentation_url":"https://docs.github.com/rest/reference/apps#create-an-installation-access-token-for-an-app","status":"422"}`
	deniedAnswer  = `{"message":"The permissions requested are not granted to this installation.","status":"422"}`
)

// refusingHub hands out ok tokens, then refuses every later one with answer.
func refusingHub(t *testing.T, ok int, answer string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method != "POST" || r.URL.Path != "/app/installations/77/access_tokens" {
			w.WriteHeader(404)
			return
		}
		asked++
		if asked <= ok {
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_fake_installation_token", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
			return
		}
		w.WriteHeader(422)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRun_ARepositoryOutsideTheInstallationSaysSoInWords(t *testing.T) {
	const want = "failed · the coding App isn't installed on scheff-of-staff/scheff-reader: on GitHub, add the repository to the App's installation or switch it to All repositories, then reply to run again"
	for name, ok := range map[string]int{"the source": 0, "the clone the bundle is applied to": 1, "the push": 2} {
		t.Run(name, func(t *testing.T) {
			rg := newRig(t, sandboxtest.HappyBody, []string{"test -f NEW.txt"})
			rg.r.GitHub.BaseURL = refusingHub(t, ok, outsideAnswer).URL
			var logs bytes.Buffer
			rg.r.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			rg.approved(t, "reader-undo")
			if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
				t.Fatal(err)
			}
			if p := rg.project(t, "reader-undo"); p.Status != vaultfs.StatusFailed {
				t.Fatalf("project = %s %v", p.Status, p.FM)
			}
			note := rg.file(t, "04_Projects/reader-undo.md")
			if !strings.Contains(note, want) {
				t.Errorf("the Log doesn't say it in words:\n%s", note)
			}
			if strings.Contains(note, "422") || strings.Contains(note, "parent installation") {
				t.Errorf("GitHub's raw answer is in the Log:\n%s", note)
			}
			if !strings.Contains(logs.String(), "answered 422") {
				t.Errorf("GitHub's answer is not in the service's log:\n%s", logs.String())
			}
		})
	}
}

func TestRun_AnotherTokenRefusalKeepsGitHubsWords(t *testing.T) {
	rg := newRig(t, sandboxtest.HappyBody, []string{"test -f NEW.txt"})
	rg.r.GitHub.BaseURL = refusingHub(t, 0, deniedAnswer).URL
	rg.approved(t, "reader-undo")
	if err := rg.r.Run(context.Background(), "reader-undo"); err != nil {
		t.Fatal(err)
	}
	note := rg.file(t, "04_Projects/reader-undo.md")
	if !strings.Contains(note, "failed · github read token: ") || !strings.Contains(note, "answered 422") {
		t.Errorf("the Log lost GitHub's words:\n%s", note)
	}
	if strings.Contains(note, "isn't installed on") {
		t.Errorf("a refusal for another reason was called a missing installation:\n%s", note)
	}
}
