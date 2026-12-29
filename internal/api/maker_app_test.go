package api

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/github"
	"github.com/scheff-of-staff/scheff-coder/internal/makerkey"
)

const appReturn = "https://dash.example/coding/setup/maker-app/created"

// str is a string field of an answer, "" when it isn't one.
func str(out map[string]any, key string) string {
	s, _ := out[key].(string)
	return s
}

// jwtIssuer is the App a JWT names.
func jwtIssuer(jwt string) string {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iss string `json:"iss"`
	}
	_ = json.Unmarshal(raw, &c)
	return c.Iss
}

func jwtVerifies(jwt string, pub *rsa.PublicKey) bool {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	return rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) == nil
}

type fakeApp struct {
	id, slug, owner, ownerType string
	perms                      map[string]string
	keys                       map[string]*rsa.PublicKey
	installation               string
}

type fakeCode struct {
	app *fakeApp
	key *rsa.PrivateKey
}

// appsFake is GitHub for the manifest flow in front of the new-project
// fake: codes trade once for the App GitHub made and its key, /app and
// the installations answer an App's JWT, and everything else (the steps
// of a new project) goes on to the projects fake, which pins its routes.
type appsFake struct {
	mu    sync.Mutex
	apps  map[string]*fakeApp
	codes map[string]fakeCode
	down  bool
	srv   *httptest.Server
}

func newAppsFake(t *testing.T, next string) *appsFake {
	t.Helper()
	u, err := url.Parse(next)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(u)
	f := &appsFake{apps: map[string]*fakeApp{}, codes: map[string]fakeCode{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !f.serve(w, r) {
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// serve answers the manifest flow's calls and says whether it did.
func (f *appsFake) serve(w http.ResponseWriter, r *http.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	code, isCode := strings.CutPrefix(r.URL.Path, "/app-manifests/")
	org, isOrg := strings.CutPrefix(r.URL.Path, "/orgs/")
	isOrg = isOrg && r.Method == http.MethodGet && strings.HasSuffix(org, "/installation")
	if !isCode && !isOrg && r.URL.Path != "/app" && !strings.HasPrefix(r.URL.Path, "/app/installations/") {
		return false
	}
	if strings.HasSuffix(r.URL.Path, "/access_tokens") {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	if f.down {
		w.WriteHeader(502)
		return true
	}
	if isCode {
		c, ok := f.codes[strings.TrimSuffix(code, "/conversions")]
		if !ok || r.Method != http.MethodPost || r.Header.Get("Authorization") != "" {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return true
		}
		delete(f.codes, strings.TrimSuffix(code, "/conversions"))
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": json.Number(c.app.id), "slug": c.app.slug, "name": c.app.slug,
			"owner": map[string]any{"login": c.app.owner, "type": c.app.ownerType}, "permissions": c.app.perms,
			"html_url": "https://github.com/apps/" + c.app.slug, "client_secret": "client-secret-value", "webhook_secret": "webhook-secret-value",
			"pem": pemText(c.key)})
		return true
	}
	jwt := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	var app *fakeApp
	if a := f.apps[jwtIssuer(jwt)]; a != nil {
		for _, pub := range a.keys {
			if jwtVerifies(jwt, pub) {
				app = a
			}
		}
	}
	if app == nil {
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"message":"A JSON web token could not be decoded"}`)
		return true
	}
	inst := map[string]any{"id": json.Number(app.installation), "account": map[string]any{"login": app.owner, "type": app.ownerType},
		"repository_selection": "all", "permissions": app.perms}
	switch {
	case r.URL.Path == "/app":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": json.Number(app.id), "slug": app.slug, "name": app.slug,
			"owner": map[string]any{"login": app.owner, "type": app.ownerType}, "permissions": app.perms, "html_url": "https://github.com/apps/" + app.slug})
	case isOrg && app.installation != "" && strings.EqualFold(strings.TrimSuffix(org, "/installation"), app.owner):
		_ = json.NewEncoder(w).Encode(inst)
	case app.installation != "" && r.URL.Path == "/app/installations/"+app.installation:
		_ = json.NewEncoder(w).Encode(inst)
	default:
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
	return true
}

func (f *appsFake) register(id, slug, owner, ownerType string, key *rsa.PrivateKey, installation string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := &fakeApp{id: id, slug: slug, owner: owner, ownerType: ownerType, installation: installation, keys: map[string]*rsa.PublicKey{},
		perms: map[string]string{"administration": "write", "contents": "write", "metadata": "read"}}
	if key != nil {
		a.keys[github.Fingerprint(key)] = &key.PublicKey
	}
	f.apps[id] = a
}

// made is GitHub making an App from the manifest; code trades for it once.
func (f *appsFake) made(t *testing.T, code, id, slug, owner string) *rsa.PrivateKey {
	t.Helper()
	key := rsaKey(t)
	f.register(id, slug, owner, "Organization", key, "")
	f.mu.Lock()
	f.codes[code] = fakeCode{app: f.apps[id], key: key}
	f.mu.Unlock()
	return key
}

func (f *appsFake) install(id, installation string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.apps[id].installation = installation
}

func (f *appsFake) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

// withApps gives the harness new projects whose maker App can be made
// on the dashboard: the deploy's App 7 (installation 77) with its key
// when withDeploy, else none; a key store; the coding App 4242; new
// projects on my-org. A new App is installed as 77 too, so the steps of
// a new project reach the projects fake's pinned installation.
func withApps(t *testing.T, h *harness, withDeploy bool) (*appsFake, *makerkey.Keeper) {
	t.Helper()
	gh, _ := withProjects(t, h)
	f := newAppsFake(t, gh.URL())
	app := h.svc.Projects.Maker.App
	app.BaseURL = f.srv.URL
	var deploy *rsa.PrivateKey
	deployID, deployInst := "", ""
	if withDeploy {
		deploy = app.CurrentKey()
		deployID, deployInst = "7", "77"
		f.register("7", "old-maker", "my-org", "Organization", deploy, "77")
	} else {
		app.SetApp("", "", nil)
	}
	store, err := makerkey.Open(t.TempDir(), strings.Repeat("seal-for-tests-", 4))
	if err != nil {
		t.Fatal(err)
	}
	k := &makerkey.Keeper{App: app, Deploy: deploy, Store: store, Owner: "my-org", CodingID: "4242", DeployID: deployID, DeployInstallation: deployInst,
		Logger: h.svc.Logger, Now: h.svc.Now}
	k.Start()
	h.svc.Keys = k
	h.svc.Dashboard = "dash-token"
	h.reregister()
	return f, k
}

func TestMakerApp_TakesOnlyTheDashboardsTokenWithTheOperatorsLogin(t *testing.T) {
	h := newHarness(t, nil)
	f, _ := withApps(t, h, false)
	f.made(t, "code-1", "901", "my-org-maker", "my-org")
	for _, c := range []struct {
		path string
		body map[string]any
	}{{"/maker/app/manifest", map[string]any{"redirect_url": appReturn}}, {"/maker/app", map[string]any{"code": "code-1"}}} {
		if rec, _ := h.doAs("POST", c.path, "", op, c.body); rec.Code != 401 {
			t.Errorf("%s without a token: %d", c.path, rec.Code)
		}
		if rec, out := h.doAs("POST", c.path, "svc-token", op, c.body); rec.Code != 403 || !strings.Contains(errText(out), "dashboard's token") {
			t.Errorf("%s with the service's token: %d %v", c.path, rec.Code, out)
		}
		if rec, out := h.doAs("POST", c.path, "dash-token", "", c.body); rec.Code != 400 || !strings.Contains(errText(out), OperatorHeader) {
			t.Errorf("%s without the operator: %d %v", c.path, rec.Code, out)
		}
	}
	if id, _ := h.svc.Projects.Maker.App.IDs(); id != "" {
		t.Fatalf("an App in use: %s", id)
	}
}

func TestMakerAppManifest_IsWhatGitHubsFormTakes(t *testing.T) {
	h := newHarness(t, nil)
	withApps(t, h, false)
	rec, out := h.doAs("POST", "/maker/app/manifest", "dash-token", op, map[string]any{"redirect_url": appReturn})
	if rec.Code != 200 || out["post_to"] != "https://github.com/organizations/my-org/settings/apps/new" || out["owner"] != "my-org" || out["name"] != "my-org-maker" {
		t.Fatalf("%d %v", rec.Code, out)
	}
	raw, _ := out["manifest"].(string)
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil || m["redirect_url"] != appReturn || m["public"] != false || m["setup_url"] != nil {
		t.Fatalf("manifest %s: %v", raw, err)
	}
	if rec, out := h.doAs("POST", "/maker/app/manifest", "dash-token", op, map[string]any{"redirect_url": "http://dash.example/x"}); rec.Code != 400 || errText(out) == "" {
		t.Fatalf("a plain-http return: %d %v", rec.Code, out)
	}
	if rec, _ := h.doAs("POST", "/maker/app/manifest", "dash-token", op, "not json"); rec.Code != 400 {
		t.Fatalf("not JSON: %d", rec.Code)
	}
}

func TestMakerApp_TheAppGitHubMadeIsInUseAtOnceAndNewProjectsWaitForItsInstallation(t *testing.T) {
	h := newHarness(t, nil)
	f, _ := withApps(t, h, false)

	_, out := h.do("GET", "/maker", "dash-token", nil)
	if out["on"] != false || !strings.HasPrefix(str(out, "off"), "no maker App yet") || out["app_writes"] != "on" || out["app_source"] != "" {
		t.Fatalf("before: %v", out)
	}
	if _, hz := h.do("GET", "/healthz", "", nil); !strings.HasPrefix(str(hz, "projects"), "off: no maker App yet") {
		t.Fatalf("healthz before: %v", hz)
	}

	key := f.made(t, "code-2", "901", "my-org-maker", "my-org")
	rec, out := h.doAs("POST", "/maker/app", "dash-token", op, map[string]any{"code": "code-2"})
	noKeyIn(t, rec)
	app, _ := out["app"].(map[string]any)
	if rec.Code != 200 || out["ok"] != true || out["changed"] != true || out["fingerprint"] != github.Fingerprint(key) || out["replaced"] != "" || app == nil ||
		app["id"] != 901.0 || app["slug"] != "my-org-maker" || app["owner"] != "my-org" ||
		app["install_url"] != "https://github.com/apps/my-org-maker/installations/new" ||
		app["settings_url"] != "https://github.com/organizations/my-org/settings/apps/my-org-maker" || app["url"] != "https://github.com/apps/my-org-maker" {
		t.Fatalf("made: %d %v", rec.Code, out)
	}
	if strings.Contains(rec.Body.String(), "secret-value") {
		t.Fatalf("a secret in the answer: %s", rec.Body.String())
	}

	_, out = h.do("GET", "/maker", "dash-token", nil)
	if out["app_id"] != "901" || out["installation_id"] != "" || out["installed"] != false || out["app_source"] != "dashboard" || out["app_slug"] != "my-org-maker" ||
		out["app_created_by"] != op || out["install_url"] != "https://github.com/apps/my-org-maker/installations/new" || out["key"] != "set" ||
		out["settings_url"] != "https://github.com/organizations/my-org/settings/apps/my-org-maker" ||
		out["on"] != false || !strings.Contains(str(out, "off"), "isn't installed on my-org yet") || out["key_source"] != "dashboard" {
		t.Fatalf("after: %v", out)
	}
	rec, out = h.do("POST", "/maker/check", "dash-token", nil)
	if rec.Code != 502 || out["ok"] != false || !strings.Contains(errText(out), "isn't installed on my-org yet") ||
		out["install_url"] != "https://github.com/apps/my-org-maker/installations/new" || out["app"] == nil {
		t.Fatalf("check before installing: %d %v", rec.Code, out)
	}
	if rec, _ := h.do("POST", "/projects", "dash-token", projectBody()); rec.Code != 503 {
		t.Fatalf("a project before installing: %d", rec.Code)
	}

	f.install("901", "77")
	rec, out = h.do("POST", "/maker/check", "dash-token", nil)
	inst, _ := out["installation"].(map[string]any)
	if rec.Code != 200 || out["ok"] != true || inst == nil || inst["id"] != 77.0 {
		t.Fatalf("check after installing: %d %v", rec.Code, out)
	}
	_, out = h.do("GET", "/maker", "dash-token", nil)
	if out["on"] != true || out["installation_id"] != "77" || out["installed"] != true || out["install_url"] != nil {
		t.Fatalf("installed: %v", out)
	}
	if rec, out := h.do("POST", "/projects", "dash-token", projectBody()); rec.Code != 201 || out["complete"] != true {
		t.Fatalf("a project: %d %v", rec.Code, out)
	}
}

func TestMakerApp_NewProjectsFindTheInstallationThemselves(t *testing.T) {
	h := newHarness(t, nil)
	f, _ := withApps(t, h, false)
	f.made(t, "code-3", "901", "my-org-maker", "my-org")
	if rec, out := h.doAs("POST", "/maker/app", "dash-token", op, map[string]any{"code": "code-3"}); rec.Code != 200 {
		t.Fatalf("made: %d %v", rec.Code, out)
	}
	f.install("901", "77")
	if rec, out := h.do("POST", "/projects", "dash-token", projectBody()); rec.Code != 201 || out["complete"] != true {
		t.Fatalf("a project without a check first: %d %v", rec.Code, out)
	}
	if _, out := h.do("GET", "/maker", "dash-token", nil); out["installation_id"] != "77" || out["on"] != true {
		t.Fatalf("after: %v", out)
	}
}

func TestMakerApp_ARefusedAppIsNamedWithItsSettingsPage(t *testing.T) {
	h := newHarness(t, nil)
	f, _ := withApps(t, h, true)
	f.made(t, "code-4", "901", "stray-maker", "someone-else")
	rec, out := h.doAs("POST", "/maker/app", "dash-token", op, map[string]any{"code": "code-4"})
	stray, _ := out["app"].(map[string]any)
	if rec.Code != 422 || !strings.Contains(errText(out), "someone-else") || stray == nil || stray["slug"] != "stray-maker" || stray["owner"] != "someone-else" ||
		stray["settings_url"] != "https://github.com/organizations/someone-else/settings/apps/stray-maker" {
		t.Fatalf("%d %v", rec.Code, out)
	}
	noKeyIn(t, rec)
	if _, out := h.do("GET", "/maker", "dash-token", nil); out["app_id"] != "7" || out["installation_id"] != "77" || out["app_source"] != "deploy" {
		t.Fatalf("after: %v", out)
	}
}

func TestMakerApp_EachRefusalHasItsCode(t *testing.T) {
	h := newHarness(t, nil)
	f, k := withApps(t, h, true)
	if rec, out := h.doAs("POST", "/maker/app", "dash-token", op, map[string]any{"code": "never-given"}); rec.Code != 422 || !strings.Contains(errText(out), "used already") {
		t.Fatalf("an unknown code: %d %v", rec.Code, out)
	}
	if rec, _ := h.doAs("POST", "/maker/app", "dash-token", op, map[string]any{"code": "../x"}); rec.Code != 400 {
		t.Fatalf("not a code: %d", rec.Code)
	}
	if rec, _ := h.doAs("POST", "/maker/app", "dash-token", op, "not json"); rec.Code != 400 {
		t.Fatalf("not JSON: %d", rec.Code)
	}
	f.made(t, "code-5", "901", "my-org-maker", "my-org")
	f.setDown(true)
	if rec, _ := h.doAs("POST", "/maker/app", "dash-token", op, map[string]any{"code": "code-5"}); rec.Code != 502 {
		t.Fatalf("GitHub down: %d", rec.Code)
	}
	f.setDown(false)
	k.Limit = 3
	rec, out := h.doAs("POST", "/maker/app", "dash-token", op, map[string]any{"code": "code-5"})
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" || !strings.Contains(errText(out), "too many") {
		t.Fatalf("one too many: %d %v", rec.Code, out)
	}
	k.Owner = ""
	if rec, out := h.doAs("POST", "/maker/app/manifest", "dash-token", op, map[string]any{"redirect_url": appReturn}); rec.Code != 503 || !strings.Contains(errText(out), "new_repo_owner") {
		t.Fatalf("no owner: %d %v", rec.Code, out)
	}
	if _, out := h.do("GET", "/maker", "dash-token", nil); !strings.HasPrefix(str(out, "app_writes"), "off: ") {
		t.Fatalf("app_writes: %v", out)
	}
}

func TestMakerApp_OffWithoutAKeyStoreOrTheDashboardsToken(t *testing.T) {
	h := newHarness(t, nil)
	withProjects(t, h)
	h.svc.Dashboard = "dash-token"
	h.reregister()
	rec, out := h.doAs("POST", "/maker/app/manifest", "dash-token", op, map[string]any{"redirect_url": appReturn})
	if rec.Code != 503 || !strings.Contains(errText(out), "off") {
		t.Fatalf("no key store: %d %v", rec.Code, out)
	}
	if _, out := h.do("GET", "/maker", "dash-token", nil); !strings.HasPrefix(str(out, "app_writes"), "off: ") {
		t.Fatalf("app_writes: %v", out)
	}
	h2 := newHarness(t, nil)
	withApps(t, h2, false)
	h2.svc.Dashboard = ""
	h2.reregister()
	if _, out := h2.do("GET", "/maker", "dash-token", nil); out["app_writes"] != "off: CODER_DASHBOARD_TOKEN is not set" {
		t.Fatalf("no dashboard token: %v", out)
	}
}

func TestMakerApp_DeleteGoesBackToTheDeploysApp(t *testing.T) {
	h := newHarness(t, nil)
	f, _ := withApps(t, h, true)
	key := f.made(t, "code-6", "901", "my-org-maker-20261207", "my-org")
	rec, out := h.doAs("POST", "/maker/app", "dash-token", op, map[string]any{"code": "code-6"})
	if rec.Code != 200 || out["replaced"] != "7" {
		t.Fatalf("made: %d %v", rec.Code, out)
	}
	rec, out = h.doAs("DELETE", "/maker/key", "dash-token", op, map[string]any{"confirm": github.Fingerprint(key)})
	if rec.Code != 200 || out["changed"] != true || out["previous"] != github.Fingerprint(key) {
		t.Fatalf("back: %d %v", rec.Code, out)
	}
	_, out = h.do("GET", "/maker", "dash-token", nil)
	if out["app_id"] != "7" || out["installation_id"] != "77" || out["app_source"] != "deploy" || out["on"] != true || out["deploy_app_id"] != "7" {
		t.Fatalf("after: %v", out)
	}
}

func TestMaker_StatusOfTheDeploysAppSaysWhereItCameFrom(t *testing.T) {
	h := newHarness(t, nil)
	withApps(t, h, true)
	_, out := h.do("GET", "/maker", "dash-token", nil)
	if out["on"] != true || out["app_id"] != "7" || out["installation_id"] != "77" || out["owner"] != "my-org" || out["key"] != "set" ||
		out["app_source"] != "deploy" || out["deploy_app_id"] != "7" || out["installed"] != true || out["app_writes"] != "on" ||
		out["install_url"] != nil || out["app_slug"] != nil {
		t.Fatalf("status: %v", out)
	}
}
