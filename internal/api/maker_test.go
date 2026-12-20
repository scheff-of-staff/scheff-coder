package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// makerGitHub is a stand-in GitHub for the maker check: the App and
// its installation, as told; it records the authorization it saw.
func makerGitHub(t *testing.T, app, installation string, code int) (*httptest.Server, *[]string) {
	t.Helper()
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/app":
			w.WriteHeader(code)
			_, _ = io.WriteString(w, app)
		case "/app/installations/77":
			_, _ = io.WriteString(w, installation)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &auths
}

const (
	goodApp  = `{"id":7,"slug":"scheff-maker","name":"Scheff maker","owner":{"login":"my-org","type":"Organization"},"permissions":{"administration":"write","contents":"write","metadata":"read"},"html_url":"https://github.com/apps/scheff-maker"}`
	goodInst = `{"id":77,"account":{"login":"my-org","type":"Organization"},"repository_selection":"all","permissions":{"administration":"write","contents":"write","metadata":"read"}}`
)

func TestMaker_StatusSaysWhatIsSetWithoutTheKey(t *testing.T) {
	h := newHarness(t, nil)
	if rec, _ := h.do("GET", "/maker", "", nil); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	rec, out := h.do("GET", "/maker", "dash-token", nil)
	if rec.Code != 200 || out["on"] != false || out["off"] != "the maker App is not configured" {
		t.Fatalf("off: %d %v", rec.Code, out)
	}
	withProjects(t, h)
	rec, out = h.do("GET", "/maker", "dash-token", nil)
	if rec.Code != 200 || out["on"] != true || out["app_id"] != "7" || out["installation_id"] != "77" || out["owner"] != "my-org" || out["key"] != "set" || out["created"] != 0.0 {
		t.Fatalf("on: %d %v", rec.Code, out)
	}
	if body := rec.Body.String(); strings.Contains(body, "PRIVATE KEY") || strings.Contains(body, "MII") {
		t.Fatalf("the key leaked: %s", body)
	}
}

func TestMakerCheck_AsksGitHubWithTheAppsJWT(t *testing.T) {
	h := newHarness(t, nil)
	if rec, out := h.do("POST", "/maker/check", "dash-token", nil); rec.Code != 503 || out["error"] == "" {
		t.Fatalf("off: %d %v", rec.Code, out)
	}
	withProjects(t, h)
	gh, auths := makerGitHub(t, goodApp, goodInst, 200)
	h.svc.Projects.Maker.App.BaseURL = gh.URL
	h.reregister()
	rec, out := h.do("POST", "/maker/check", "dash-token", nil)
	if rec.Code != 200 || out["ok"] != true || out["checked_at"] != "2026-12-07T12:00:00Z" {
		t.Fatalf("%d %v", rec.Code, out)
	}
	app, _ := out["app"].(map[string]any)
	if app["slug"] != "scheff-maker" || app["owner"] != "my-org" || app["settings_url"] != "https://github.com/organizations/my-org/settings/apps/scheff-maker" || app["url"] != "https://github.com/apps/scheff-maker" {
		t.Fatalf("app %v", app)
	}
	inst, _ := out["installation"].(map[string]any)
	if inst["account"] != "my-org" || inst["repository_selection"] != "all" || inst["id"] != 77.0 {
		t.Fatalf("installation %v", inst)
	}
	if notes, _ := out["notes"].([]any); len(notes) != 0 {
		t.Fatalf("notes %v", notes)
	}
	if len(*auths) != 2 {
		t.Fatalf("calls %v", *auths)
	}
	for _, a := range *auths {
		if !strings.Contains(a, " Bearer ") || strings.Count(a, ".") != 2 {
			t.Fatalf("not the App's JWT: %q", a)
		}
	}
	if rec, _ := h.do("POST", "/maker/check", "", nil); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
}

func TestMakerCheck_NotesWhatIsWrong(t *testing.T) {
	h := newHarness(t, nil)
	withProjects(t, h)
	gh, _ := makerGitHub(t,
		`{"id":7,"slug":"scheff-maker","name":"Scheff maker","owner":{"login":"someone","type":"User"},"permissions":{"contents":"write","metadata":"read"},"html_url":"https://github.com/apps/scheff-maker"}`,
		`{"id":77,"account":{"login":"other-org","type":"Organization"},"repository_selection":"selected","permissions":{"contents":"write","metadata":"read"}}`, 200)
	h.svc.Projects.Maker.App.BaseURL = gh.URL
	h.reregister()
	rec, out := h.do("POST", "/maker/check", "dash-token", nil)
	if rec.Code != 200 || out["ok"] != false {
		t.Fatalf("%d %v", rec.Code, out)
	}
	notes, _ := out["notes"].([]any)
	want := []string{"the installation is on other-org, not on my-org (new_repo_owner)", "the App lacks administration: write (has none)",
		"installed on selected repositories only: a repository it creates may be outside them"}
	if len(notes) != len(want) {
		t.Fatalf("notes %v", notes)
	}
	for i, n := range notes {
		if n != want[i] {
			t.Errorf("note %d = %q, want %q", i, n, want[i])
		}
	}
	if app, _ := out["app"].(map[string]any); app["settings_url"] != "https://github.com/settings/apps/scheff-maker" {
		t.Fatalf("a user-owned App's settings: %v", app)
	}
	// GitHub refusing the key: 502 with its words, no notes.
	gh2, _ := makerGitHub(t, `{"message":"A JSON web token could not be decoded"}`, goodInst, 401)
	h.svc.Projects.Maker.App.BaseURL = gh2.URL
	h.reregister()
	rec, out = h.do("POST", "/maker/check", "dash-token", nil)
	if rec.Code != 502 || out["ok"] != false || !strings.HasPrefix(out["error"].(string), "GitHub didn't accept the maker App's key") || !strings.Contains(out["error"].(string), "401") {
		t.Fatalf("refused: %d %v", rec.Code, out)
	}
}
