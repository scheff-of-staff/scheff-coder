package makerkey

import (
	"bytes"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/github"
)

const (
	operator   = "op@example.com"
	dashReturn = "https://dash.example/coding/setup/maker-app/created"
)

func makerPerms() map[string]string {
	return map[string]string{"administration": "write", "contents": "write", "metadata": "read"}
}

// ghApp is an App as GitHub holds it: its keys, and where it is
// installed once it is.
type ghApp struct {
	id, slug, owner, ownerType string
	perms                      map[string]string
	keys                       map[string]*rsa.PublicKey
	installation, selection    string
}

type madeCode struct {
	app *ghApp
	key *rsa.PrivateKey
}

// appsGitHub is GitHub for the manifest flow: a code GitHub gave for an
// App it made trades once for that App and its key; /app answers an
// App's JWT signed by one of its keys; an organisation's installation
// is found by the App's JWT once the App is installed there.
type appsGitHub struct {
	mu          sync.Mutex
	apps        map[string]*ghApp
	codes       map[string]madeCode
	conversions int
	calls       []string
	down        bool
	srv         *httptest.Server
}

func newAppsGitHub(t *testing.T) *appsGitHub {
	t.Helper()
	g := &appsGitHub{apps: map[string]*ghApp{}, codes: map[string]madeCode{}}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *appsGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, r.Method+" "+r.URL.Path)
	w.Header().Set("Content-Type", "application/json")
	if g.down {
		w.WriteHeader(502)
		_, _ = io.WriteString(w, `{"message":"Server Error"}`)
		return
	}
	if code, ok := strings.CutPrefix(r.URL.Path, "/app-manifests/"); ok && r.Method == http.MethodPost {
		g.conversions++
		code = strings.TrimSuffix(code, "/conversions")
		if r.Header.Get("Authorization") != "" {
			w.WriteHeader(400)
			return
		}
		c, ok := g.codes[code]
		if !ok {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		delete(g.codes, code)
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": json.Number(c.app.id), "slug": c.app.slug, "name": c.app.slug,
			"owner": map[string]any{"login": c.app.owner, "type": c.app.ownerType}, "permissions": c.app.perms, "events": []string{},
			"html_url": "https://github.com/apps/" + c.app.slug, "client_id": "Iv1.client-id", "client_secret": "client-secret-value",
			"webhook_secret": "webhook-secret-value", "pem": pemOf(c.key)})
		return
	}
	jwt := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	var app *ghApp
	if a := g.apps[issuer(jwt)]; a != nil {
		for _, pub := range a.keys {
			if signedBy(jwt, pub) {
				app = a
			}
		}
	}
	if app == nil {
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"message":"A JSON web token could not be decoded"}`)
		return
	}
	inst := func() {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": json.Number(app.installation), "account": map[string]any{"login": app.owner, "type": app.ownerType},
			"repository_selection": app.selection, "permissions": app.perms})
	}
	org, isOrg := strings.CutPrefix(r.URL.Path, "/orgs/")
	switch {
	case r.URL.Path == "/app":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": json.Number(app.id), "slug": app.slug, "name": app.slug,
			"owner": map[string]any{"login": app.owner, "type": app.ownerType}, "permissions": app.perms, "html_url": "https://github.com/apps/" + app.slug})
	case isOrg && strings.HasSuffix(org, "/installation") && app.installation != "" && strings.EqualFold(strings.TrimSuffix(org, "/installation"), app.owner):
		inst()
	case r.URL.Path == "/app/installations/"+app.installation && app.installation != "":
		inst()
	default:
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}

// register is an App GitHub has, with key and, when installation isn't
// "", installed there.
func (g *appsGitHub) register(id, slug, owner, ownerType string, perms map[string]string, key *rsa.PrivateKey, installation, selection string) *ghApp {
	g.mu.Lock()
	defer g.mu.Unlock()
	a := &ghApp{id: id, slug: slug, owner: owner, ownerType: ownerType, perms: perms, keys: map[string]*rsa.PublicKey{},
		installation: installation, selection: selection}
	if key != nil {
		a.keys[github.Fingerprint(key)] = &key.PublicKey
	}
	g.apps[id] = a
	return a
}

// made is GitHub making an App from the manifest: it exists from now on,
// and code trades once for it and its first key.
func (g *appsGitHub) made(t *testing.T, code, id, slug, owner, ownerType string, perms map[string]string) *rsa.PrivateKey {
	t.Helper()
	key := newKey(t)
	a := g.register(id, slug, owner, ownerType, perms, key, "", "")
	g.mu.Lock()
	g.codes[code] = madeCode{app: a, key: key}
	g.mu.Unlock()
	return key
}

func (g *appsGitHub) install(id, installation, selection string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.apps[id].installation, g.apps[id].selection = installation, selection
}

func (g *appsGitHub) addKey(id string, k *rsa.PrivateKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.apps[id].keys[github.Fingerprint(k)] = &k.PublicKey
}

func (g *appsGitHub) revokeKey(id string, k *rsa.PrivateKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.apps[id].keys, github.Fingerprint(k))
}

func (g *appsGitHub) setDown(down bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.down = down
}

func (g *appsGitHub) traded() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.conversions
}

func (g *appsGitHub) asked() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...)
}

// appRig is the keeper as the service builds it: the deploy's maker App
// 7 on my-org (installation 77) with its key when withDeploy, else no
// maker App at all; the coding App is 4242; new projects go to my-org.
type appRig struct {
	k      *Keeper
	s      *Store
	dir    string
	app    *github.App
	gh     *appsGitHub
	deploy *rsa.PrivateKey
	now    time.Time
	logs   *bytes.Buffer
}

func newAppRig(t *testing.T, withDeploy bool) *appRig {
	t.Helper()
	r := &appRig{gh: newAppsGitHub(t), now: at, logs: &bytes.Buffer{}}
	r.s, r.dir = openStore(t)
	if withDeploy {
		r.deploy = newKey(t)
		r.gh.register("7", "old-maker", "my-org", "Organization", makerPerms(), r.deploy, "77", "all")
	}
	r.restart()
	return r
}

// restart is the service starting again: a fresh App from the deploy's
// settings and a fresh keeper on the same data folder.
func (r *appRig) restart() {
	r.app = &github.App{Key: r.deploy, BaseURL: r.gh.srv.URL}
	deployID, deployInst := "", ""
	if r.deploy != nil {
		deployID, deployInst = "7", "77"
		r.app.ID, r.app.InstallationID = deployID, deployInst
	}
	r.k = &Keeper{App: r.app, Deploy: r.deploy, Store: r.s, Owner: "my-org", CodingID: "4242", DeployID: deployID, DeployInstallation: deployInst,
		Logger: slog.New(slog.NewJSONHandler(r.logs, nil)), Now: func() time.Time { return r.now }}
	r.k.Start()
}

func (r *appRig) create(t *testing.T, code string) Made {
	t.Helper()
	made, err := r.k.Create(ctx, code, operator)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return made
}

func ids(a *github.App) string {
	id, inst := a.IDs()
	return id + "/" + inst
}

func TestManifest_IsTheMakersOnTheOwnerWithTheDashboardsReturn(t *testing.T) {
	r := newAppRig(t, false)
	m, err := r.k.Manifest(dashReturn)
	if err != nil {
		t.Fatal(err)
	}
	if m.PostTo != "https://github.com/organizations/my-org/settings/apps/new" || m.Owner != "my-org" || m.Name != "my-org-maker" {
		t.Fatalf("manifest = %+v", m)
	}
	var got struct {
		Name     string            `json:"name"`
		Redirect string            `json:"redirect_url"`
		Public   bool              `json:"public"`
		Perms    map[string]string `json:"default_permissions"`
	}
	if err := json.Unmarshal([]byte(m.JSON), &got); err != nil {
		t.Fatalf("not JSON: %v: %s", err, m.JSON)
	}
	if got.Name != "my-org-maker" || got.Redirect != dashReturn || got.Public || !maps.Equal(got.Perms, makerPerms()) || strings.Contains(m.JSON, "setup_url") {
		t.Fatalf("manifest JSON = %s", m.JSON)
	}
	// Nothing changes and GitHub isn't asked: GitHub makes the App when
	// the operator clicks on its own page.
	if calls := r.gh.asked(); len(calls) != 0 {
		t.Fatalf("GitHub asked: %v", calls)
	}
	if h, _ := r.s.History(10); len(h) != 0 {
		t.Fatalf("audited: %+v", h)
	}
}

func TestManifest_NamesASecondAppApart(t *testing.T) {
	r := newAppRig(t, true)
	m, err := r.k.Manifest(dashReturn)
	if err != nil || m.Name != "my-org-maker-20261227" {
		t.Fatalf("with an App in use: %+v %v", m, err)
	}
	r.k.Owner = strings.Repeat("a", 39)
	m, err = r.k.Manifest(dashReturn)
	if err != nil || len(m.Name) > 34 || !strings.HasSuffix(m.Name, "-maker-20261227") || !strings.HasPrefix(m.Name, "aaa") {
		t.Fatalf("a long owner: %q (%d) %v", m.Name, len(m.Name), err)
	}
	if m.PostTo != "https://github.com/organizations/"+r.k.Owner+"/settings/apps/new" {
		t.Fatalf("post to %s", m.PostTo)
	}
}

func TestManifest_TakesOnlyAnHTTPSReturn(t *testing.T) {
	r := newAppRig(t, false)
	for _, bad := range []string{"", "/coding/setup/maker-app/created", "http://dash.example/created", "https://user:pw@dash.example/created",
		"https://dash.example/created#x", "https:///created", "javascript:alert(1)", "https://dash.example/" + strings.Repeat("a", 600)} {
		if _, err := r.k.Manifest(bad); !errors.Is(err, ErrInput) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// GitHub goes back to the return exactly as it is written, and the
// dashboard expects it as it sent it: a return that reads differently
// once parsed is refused, not tidied.
func TestManifest_TakesAReturnOnlyAsItIsWritten(t *testing.T) {
	r := newAppRig(t, false)
	for _, bad := range []string{"HTTPS://dash.example/coding/setup/maker-app/created", "https://dash.example/coding setup/created"} {
		if _, err := r.k.Manifest(bad); !errors.Is(err, ErrInput) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestManifest_OffWithoutAStoreOrAnOwner(t *testing.T) {
	r := newAppRig(t, false)
	r.k.Owner = ""
	if _, err := r.k.Manifest(dashReturn); !errors.Is(err, ErrOff) || !strings.Contains(err.Error(), "new_repo_owner") {
		t.Fatalf("no owner: %v", err)
	}
	off := &Keeper{App: &github.App{}, Owner: "my-org", Off: "CODER_MAKER_KEY_SEAL is not set (the deploy generates it)"}
	off.Start()
	if _, err := off.Manifest(dashReturn); !errors.Is(err, ErrOff) || !strings.Contains(err.Error(), "CODER_MAKER_KEY_SEAL") {
		t.Fatalf("no store: %v", err)
	}
}

func TestCreate_TradesGitHubsCodeSealsTheKeyAndUsesTheAppAtOnce(t *testing.T) {
	r := newAppRig(t, false)
	key := r.gh.made(t, "code-1", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	made := r.create(t, "code-1")
	fp := github.Fingerprint(key)
	if made.ID != "901" || made.Slug != "my-org-maker" || made.Owner != "my-org" || made.Fingerprint != fp || made.Replaced != "" ||
		made.InstallURL != "https://github.com/apps/my-org-maker/installations/new" ||
		made.SettingsURL != "https://github.com/organizations/my-org/settings/apps/my-org-maker" || made.HTMLURL != "https://github.com/apps/my-org-maker" {
		t.Fatalf("made = %+v", made)
	}
	// In use at once: the App's id and key, its installation still to find.
	if ids(r.app) != "901/" || !r.app.CurrentKey().Equal(key) {
		t.Fatalf("the App in use: %s", ids(r.app))
	}
	rec, err := r.s.Load()
	if err != nil || rec == nil || rec.AppID != "901" || rec.App == nil || rec.Key == nil || rec.Previous != nil {
		t.Fatalf("record = %+v %v", rec, err)
	}
	if a := rec.App; a.Slug != "my-org-maker" || a.Name != "my-org-maker" || a.Owner != "my-org" || a.Installation != "" ||
		a.CreatedBy != operator || a.CreatedAt != "2026-12-27T10:00:00Z" {
		t.Fatalf("the App's record = %+v", a)
	}
	if k, err := r.s.Unseal("901", rec.Key); err != nil || !k.Equal(key) || rec.Key.Fingerprint != fp || rec.Key.SetBy != operator {
		t.Fatalf("sealed: %v", err)
	}
	st := r.k.Status()
	if st.AppSource != "dashboard" || st.Source != "dashboard" || st.Fingerprint != fp || st.AppID != "901" || st.Installation != "" ||
		st.App == nil || st.App.Slug != "my-org-maker" || st.DeployApp != "" || st.AppWrites != "on" {
		t.Fatalf("status = %+v", st)
	}
	h, _ := r.s.History(10)
	if len(h) != 1 || h[0].Action != "app-created" || h[0].By != operator || h[0].App != "901" || h[0].Slug != "my-org-maker" || h[0].Fingerprint != fp || !h[0].OK {
		t.Fatalf("history = %+v", h)
	}
	// The code was GitHub's to give once.
	if _, err := r.k.Create(ctx, "code-1", operator); !errors.Is(err, ErrRefused) {
		t.Fatalf("the code again: %v", err)
	}
	if ids(r.app) != "901/" {
		t.Fatalf("a used code changed the App: %s", ids(r.app))
	}
}

func TestCreate_ReplacesTheDeploysAppAndSaysWhich(t *testing.T) {
	r := newAppRig(t, true)
	key := r.gh.made(t, "code-2", "901", "my-org-maker-20261227", "my-org", "Organization", makerPerms())
	made := r.create(t, "code-2")
	if made.Replaced != "7" || ids(r.app) != "901/" || !r.app.CurrentKey().Equal(key) {
		t.Fatalf("made = %+v, in use %s", made, ids(r.app))
	}
	st := r.k.Status()
	if st.AppSource != "dashboard" || st.DeployApp != "7" || st.Deploy != github.Fingerprint(r.deploy) {
		t.Fatalf("status = %+v", st)
	}
	h, _ := r.s.History(1)
	if len(h) != 1 || !strings.Contains(h[0].Reason, "App 7") {
		t.Fatalf("the audit doesn't say what it replaced: %+v", h)
	}
}

func TestCreate_RefusesAnAppThatIsNotTheMakerThisServiceNeeds(t *testing.T) {
	more := makerPerms()
	more["pull_requests"] = "write"
	less := map[string]string{"contents": "write", "metadata": "read"}
	for _, c := range []struct {
		name, id, owner, ownerType string
		perms                      map[string]string
		words, settings            string
	}{
		{"another organisation", "901", "someone-else", "Organization", makerPerms(), "someone-else", "https://github.com/organizations/someone-else/settings/apps/stray-maker"},
		{"an account", "901", "my-org", "User", makerPerms(), "organisation", "https://github.com/settings/apps/stray-maker"},
		{"more permissions", "901", "my-org", "Organization", more, "pull_requests", "https://github.com/organizations/my-org/settings/apps/stray-maker"},
		{"fewer permissions", "901", "my-org", "Organization", less, "administration", "https://github.com/organizations/my-org/settings/apps/stray-maker"},
		{"the coding App", "4242", "my-org", "Organization", makerPerms(), "coding App", "https://github.com/organizations/my-org/settings/apps/stray-maker"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newAppRig(t, true)
			r.gh.made(t, "code-x", c.id, "stray-maker", c.owner, c.ownerType, c.perms)
			_, err := r.k.Create(ctx, "code-x", operator)
			if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), c.words) || !strings.Contains(err.Error(), "stray-maker") {
				t.Fatalf("err = %v", err)
			}
			stray := StrayApp(err)
			if stray == nil || stray.Slug != "stray-maker" || stray.Owner != c.owner || stray.SettingsURL != c.settings {
				t.Fatalf("stray = %+v", stray)
			}
			// Nothing changed: the deploy's App, no record, an audit line.
			if ids(r.app) != "7/77" || !r.app.CurrentKey().Equal(r.deploy) {
				t.Fatalf("the App in use: %s", ids(r.app))
			}
			if rec, _ := r.s.Load(); rec != nil {
				t.Fatalf("stored: %+v", rec)
			}
			h, _ := r.s.History(10)
			if len(h) != 1 || h[0].Action != "app-refused" || h[0].OK || h[0].App != c.id || h[0].Slug != "stray-maker" || h[0].Reason == "" || h[0].By != operator {
				t.Fatalf("history = %+v", h)
			}
		})
	}
}

func TestCreate_GitHubNotKnowingTheCodeChangesNothing(t *testing.T) {
	r := newAppRig(t, true)
	_, err := r.k.Create(ctx, "never-given", operator)
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "used already") || !strings.Contains(err.Error(), "hour") {
		t.Fatalf("an unknown code: %v", err)
	}
	r.gh.made(t, "code-3", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.gh.setDown(true)
	if _, err := r.k.Create(ctx, "code-3", operator); !errors.Is(err, ErrGitHub) || strings.Contains(err.Error(), "code-3") {
		t.Fatalf("GitHub down: %v", err)
	}
	if ids(r.app) != "7/77" || !r.app.CurrentKey().Equal(r.deploy) {
		t.Fatalf("the App in use: %s", ids(r.app))
	}
	if rec, _ := r.s.Load(); rec != nil {
		t.Fatalf("stored: %+v", rec)
	}
	// GitHub back: the code GitHub didn't trade still trades.
	r.gh.setDown(false)
	if made := r.create(t, "code-3"); made.ID != "901" {
		t.Fatalf("made = %+v", made)
	}
}

func TestCreate_NeedsTheStoreTheOwnerAndWhoAsked(t *testing.T) {
	r := newAppRig(t, false)
	r.gh.made(t, "code-4", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	if _, err := r.k.Create(ctx, "code-4", ""); !errors.Is(err, ErrInput) {
		t.Fatalf("nobody asked: %v", err)
	}
	for _, code := range []string{"", "../x", "a/b", "a b"} {
		if _, err := r.k.Create(ctx, code, operator); !errors.Is(err, ErrInput) {
			t.Fatalf("%q: %v", code, err)
		}
	}
	r.k.Owner = ""
	if _, err := r.k.Create(ctx, "code-4", operator); !errors.Is(err, ErrOff) {
		t.Fatalf("no owner: %v", err)
	}
	off := &Keeper{App: r.app, Owner: "my-org", Off: "CODER_MAKER_KEY_SEAL is not set (the deploy generates it)"}
	off.Start()
	if _, err := off.Create(ctx, "code-4", operator); !errors.Is(err, ErrOff) {
		t.Fatalf("no store: %v", err)
	}
	if n := r.gh.traded(); n != 0 {
		t.Fatalf("GitHub asked %d times", n)
	}
}

func TestCreate_CountsAgainstTheHourlyLimit(t *testing.T) {
	r := newAppRig(t, true)
	r.k.Limit = 2
	for i := 0; i < 2; i++ {
		if _, err := r.k.Create(ctx, "never-given", operator); !errors.Is(err, ErrRefused) {
			t.Fatalf("try %d: %v", i, err)
		}
	}
	r.gh.made(t, "code-5", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	if _, err := r.k.Create(ctx, "code-5", operator); !errors.Is(err, ErrBusy) || Wait(err) <= 0 {
		t.Fatalf("one too many: %v", err)
	}
	// A key change shares the limit: it is one more key request.
	if _, err := r.k.Replace(ctx, Request{PEM: pemOf(newKey(t)), By: operator, DryRun: true}); !errors.Is(err, ErrBusy) {
		t.Fatalf("a key change after: %v", err)
	}
	if n := r.gh.traded(); n != 2 {
		t.Fatalf("GitHub traded %d codes", n)
	}
	r.now = r.now.Add(time.Hour)
	if made := r.create(t, "code-5"); made.ID != "901" {
		t.Fatalf("an hour later: %+v", made)
	}
}

func TestCreate_NoKeyCodeOrSecretReachesTheLogOrTheFiles(t *testing.T) {
	r := newAppRig(t, true)
	key := r.gh.made(t, "code-secret-6", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.create(t, "code-secret-6")
	_, _ = r.k.Create(ctx, "code-secret-7", operator)
	r.gh.made(t, "code-secret-8", "902", "stray", "someone-else", "Organization", makerPerms())
	_, _ = r.k.Create(ctx, "code-secret-8", operator)
	texts := map[string]string{"log": r.logs.String()}
	for _, name := range []string{RecordFile, AuditFile} {
		b, err := os.ReadFile(filepath.Join(r.dir, name))
		if err != nil {
			t.Fatal(err)
		}
		texts[name] = string(b)
	}
	for where, text := range texts {
		if leaks(text, key) || strings.Contains(text, "code-secret") || strings.Contains(text, "client-secret") || strings.Contains(text, "webhook-secret") ||
			strings.Contains(text, "Iv1.client-id") {
			t.Errorf("%s gives something away:\n%s", where, text)
		}
	}
}

func TestStart_AnAppMadeHereWinsOverTheDeploysAfterARestart(t *testing.T) {
	r := newAppRig(t, true)
	key := r.gh.made(t, "code-9", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.create(t, "code-9")
	r.gh.install("901", "9001", "all")
	if _, err := r.k.Installation(ctx); err != nil {
		t.Fatal(err)
	}
	r.restart()
	if ids(r.app) != "901/9001" || !r.app.CurrentKey().Equal(key) {
		t.Fatalf("after a restart: %s", ids(r.app))
	}
	st := r.k.Status()
	if st.AppSource != "dashboard" || st.Source != "dashboard" || st.App == nil || st.App.Installation != "9001" || st.DeployApp != "7" || st.Problem != "" {
		t.Fatalf("status = %+v", st)
	}
}

func TestStart_AnAppMadeHereThatDoesNotOpenFallsBackToTheDeploys(t *testing.T) {
	r := newAppRig(t, true)
	r.gh.made(t, "code-10", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.create(t, "code-10")
	other, err := Open(r.dir, otherSeal)
	if err != nil {
		t.Fatal(err)
	}
	r.s = other
	r.restart()
	if ids(r.app) != "7/77" || !r.app.CurrentKey().Equal(r.deploy) {
		t.Fatalf("in use: %s", ids(r.app))
	}
	st := r.k.Status()
	if st.AppSource != "deploy" || st.Source != "deploy" || !strings.Contains(st.Problem, "my-org-maker") || !strings.Contains(st.Problem, "CODER_MAKER_KEY_SEAL") {
		t.Fatalf("status = %+v", st)
	}
	// Without a deploy App, nothing is in use.
	f := newAppRig(t, false)
	f.gh.made(t, "code-11", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	f.create(t, "code-11")
	f.s, _ = Open(f.dir, otherSeal)
	f.restart()
	if ids(f.app) != "/" || f.app.HasKey() || f.k.Status().AppSource != "" {
		t.Fatalf("no deploy App: %s %+v", ids(f.app), f.k.Status())
	}
}

func TestInstallation_FindsTheAppMadeHereOnTheOwnerAndRecordsIt(t *testing.T) {
	r := newAppRig(t, false)
	r.gh.made(t, "code-12", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.create(t, "code-12")
	_, err := r.k.Installation(ctx)
	if !errors.Is(err, ErrNotInstalled) || !strings.Contains(err.Error(), "my-org-maker") || !strings.Contains(err.Error(), "my-org") ||
		!strings.Contains(err.Error(), "All repositories") {
		t.Fatalf("not installed yet: %v", err)
	}
	r.gh.install("901", "9001", "all")
	inst, err := r.k.Installation(ctx)
	if err != nil || inst.ID != 9001 || inst.Account.Login != "my-org" || inst.RepositorySelection != "all" {
		t.Fatalf("installed: %+v %v", inst, err)
	}
	if ids(r.app) != "901/9001" {
		t.Fatalf("in use: %s", ids(r.app))
	}
	rec, _ := r.s.Load()
	if rec.App.Installation != "9001" {
		t.Fatalf("record = %+v", rec.App)
	}
	h, _ := r.s.History(10)
	if h[0].Action != "installed" || !strings.Contains(h[0].Reason, "9001") || h[0].App != "901" {
		t.Fatalf("history = %+v", h)
	}
	// Asking again records nothing new; a new installation is recorded.
	if _, err := r.k.Installation(ctx); err != nil {
		t.Fatal(err)
	}
	if again, _ := r.s.History(10); len(again) != len(h) {
		t.Fatalf("recorded twice: %+v", again)
	}
	r.gh.install("901", "9002", "all")
	if inst, err := r.k.Installation(ctx); err != nil || inst.ID != 9002 || ids(r.app) != "901/9002" {
		t.Fatalf("reinstalled: %+v %v %s", inst, err, ids(r.app))
	}
	if rec, _ := r.s.Load(); rec.App.Installation != "9002" {
		t.Fatalf("record = %+v", rec.App)
	}
}

// A key change holds the writing lock across GitHub's answer; a check
// that finds nothing new to record doesn't wait for it.
func TestInstallation_AKnownInstallationDoesNotWaitOnAKeyChange(t *testing.T) {
	r := newAppRig(t, false)
	r.gh.made(t, "code-18", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.create(t, "code-18")
	r.gh.install("901", "9001", "all")
	if _, err := r.k.Installation(ctx); err != nil {
		t.Fatal(err)
	}
	r.k.writing.Lock()
	done := make(chan error, 1)
	go func() { _, err := r.k.Installation(ctx); done <- err }()
	select {
	case err := <-done:
		r.k.writing.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		r.k.writing.Unlock()
		<-done
		t.Fatal("the check waited on the key change")
	}
}

// Two checks at once both find the installation missing before either
// records it: the second one to record it changes nothing.
func TestInstallation_TwoChecksAtOnceRecordItOnce(t *testing.T) {
	r := newAppRig(t, false)
	r.gh.made(t, "code-19", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.create(t, "code-19")
	r.gh.install("901", "9001", "all")
	info, err := r.k.Installation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := r.s.History(10)
	r.k.recordInstallation("901", "9001", info)
	if after, _ := r.s.History(10); len(after) != len(before) {
		t.Fatalf("recorded twice: %+v", after)
	}
}

func TestInstallation_TheDeploysAppIsAskedByItsId(t *testing.T) {
	r := newAppRig(t, true)
	inst, err := r.k.Installation(ctx)
	if err != nil || inst.ID != 77 {
		t.Fatalf("the deploy's: %+v %v", inst, err)
	}
	for _, c := range r.gh.asked() {
		if strings.HasPrefix(c, "GET /orgs/") {
			t.Fatalf("the deploy's installation looked up by organisation: %v", r.gh.asked())
		}
	}
	if h, _ := r.s.History(10); len(h) != 0 {
		t.Fatalf("audited: %+v", h)
	}
}

func TestEnsureInstallation_OnlyAsksWhenItIsMissing(t *testing.T) {
	r := newAppRig(t, true)
	if err := r.k.EnsureInstallation(ctx); err != nil || len(r.gh.asked()) != 0 {
		t.Fatalf("the deploy's App has one: %v %v", err, r.gh.asked())
	}
	r.gh.made(t, "code-13", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.create(t, "code-13")
	if err := r.k.EnsureInstallation(ctx); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("not installed: %v", err)
	}
	r.gh.install("901", "9001", "all")
	if err := r.k.EnsureInstallation(ctx); err != nil || ids(r.app) != "901/9001" {
		t.Fatalf("installed: %v %s", err, ids(r.app))
	}
	n := len(r.gh.asked())
	if err := r.k.EnsureInstallation(ctx); err != nil || len(r.gh.asked()) != n {
		t.Fatalf("asked again: %v", err)
	}
}

func TestReplace_OnAnAppMadeHereKeepsTheApp(t *testing.T) {
	r := newAppRig(t, true)
	first := r.gh.made(t, "code-14", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.create(t, "code-14")
	r.gh.install("901", "9001", "all")
	if _, err := r.k.Installation(ctx); err != nil {
		t.Fatal(err)
	}
	second := newKey(t)
	r.gh.addKey("901", second)
	res, err := r.k.Replace(ctx, Request{PEM: pemOf(second), By: operator, Confirm: github.Fingerprint(second)})
	if err != nil || !res.Changed || res.Previous != github.Fingerprint(first) || res.App.ID != 901 {
		t.Fatalf("replace: %+v %v", res, err)
	}
	rec, _ := r.s.Load()
	if rec.AppID != "901" || rec.App == nil || rec.App.Installation != "9001" || rec.App.Slug != "my-org-maker" ||
		rec.Key.Fingerprint != github.Fingerprint(second) || rec.Previous == nil || rec.Previous.Fingerprint != github.Fingerprint(first) {
		t.Fatalf("record = %+v", rec)
	}
	// GitHub refusing the first key: the service lets go of it, and keeps the App.
	r.gh.revokeKey("901", first)
	held := r.k.CheckHeld(ctx)
	if len(held) == 0 || held[0].Role != "previous" || !held[0].Dropped {
		t.Fatalf("held = %+v", held)
	}
	if rec, _ := r.s.Load(); rec.App == nil || rec.App.Installation != "9001" || rec.Previous != nil {
		t.Fatalf("after letting go: %+v", rec)
	}
	r.restart()
	if ids(r.app) != "901/9001" || !r.app.CurrentKey().Equal(second) {
		t.Fatalf("after a restart: %s", ids(r.app))
	}
}

func TestRemove_FromAnAppMadeHereGoesBackToTheDeploysApp(t *testing.T) {
	r := newAppRig(t, true)
	key := r.gh.made(t, "code-15", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.create(t, "code-15")
	if _, err := r.k.Remove(operator, "SHA256:not-this-one"); !errors.Is(err, ErrConfirm) {
		t.Fatalf("a wrong fingerprint: %v", err)
	}
	res, err := r.k.Remove(operator, github.Fingerprint(key))
	if err != nil || !res.Changed || res.InUse != github.Fingerprint(r.deploy) || res.Previous != github.Fingerprint(key) {
		t.Fatalf("remove: %+v %v", res, err)
	}
	if ids(r.app) != "7/77" || !r.app.CurrentKey().Equal(r.deploy) {
		t.Fatalf("in use: %s", ids(r.app))
	}
	if rec, _ := r.s.Load(); rec != nil {
		t.Fatalf("still stored: %+v", rec)
	}
	st := r.k.Status()
	if st.AppSource != "deploy" || st.App != nil || st.AppID != "7" || st.Installation != "77" {
		t.Fatalf("status = %+v", st)
	}
	h, _ := r.s.History(1)
	if h[0].Action != "remove" || h[0].App != "901" || !strings.Contains(h[0].Reason, "App 7") {
		t.Fatalf("history = %+v", h)
	}
	r.restart()
	if ids(r.app) != "7/77" {
		t.Fatalf("after a restart: %s", ids(r.app))
	}
}

func TestRemove_WithoutADeployAppLeavesNone(t *testing.T) {
	r := newAppRig(t, false)
	key := r.gh.made(t, "code-16", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.create(t, "code-16")
	res, err := r.k.Remove(operator, github.Fingerprint(key))
	if err != nil || res.InUse != "" || ids(r.app) != "/" || r.app.HasKey() {
		t.Fatalf("remove: %+v %v %s", res, err, ids(r.app))
	}
	if st := r.k.Status(); st.AppSource != "" || st.Source != "" {
		t.Fatalf("status = %+v", st)
	}
}

func TestCheckHeld_AsksAboutTheDeploysKeyAsTheDeploysApp(t *testing.T) {
	r := newAppRig(t, true)
	r.gh.made(t, "code-17", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.create(t, "code-17")
	held := r.k.CheckHeld(ctx)
	if len(held) != 1 || held[0].Role != "deploy" || !held[0].Accepted || held[0].Fingerprint != github.Fingerprint(r.deploy) {
		t.Fatalf("held = %+v", held)
	}
	r.gh.revokeKey("7", r.deploy)
	if held := r.k.CheckHeld(ctx); len(held) != 1 || held[0].Accepted || held[0].Err != "" {
		t.Fatalf("revoked: %+v", held)
	}
}

func TestReplace_NeedsAnApp(t *testing.T) {
	r := newAppRig(t, false)
	_, err := r.k.Replace(ctx, Request{PEM: pemOf(newKey(t)), By: operator, DryRun: true})
	if !errors.Is(err, ErrNothing) || !strings.Contains(err.Error(), "no maker App") {
		t.Fatalf("no App: %v", err)
	}
	if n := len(r.gh.asked()); n != 0 {
		t.Fatalf("GitHub asked %d times", n)
	}
}

// Pasting a key before there is an App says so every time, and never
// uses up the tries the operator needs to make the App.
func TestReplace_WithoutAnAppDoesNotCountAgainstTheLimit(t *testing.T) {
	r := newAppRig(t, false)
	pem := pemOf(newKey(t))
	for i := 1; i <= 12; i++ {
		if _, err := r.k.Replace(ctx, Request{PEM: pem, By: operator, DryRun: true}); !errors.Is(err, ErrNothing) {
			t.Fatalf("try %d: %v", i, err)
		}
	}
	r.gh.made(t, "code-20", "901", "my-org-maker", "my-org", "Organization", makerPerms())
	r.create(t, "code-20")
}

func TestStatus_SaysWhereTheAppCameFromAndWhetherOneCanBeMadeHere(t *testing.T) {
	r := newAppRig(t, true)
	st := r.k.Status()
	if st.AppSource != "deploy" || st.AppID != "7" || st.Installation != "77" || st.DeployApp != "7" || st.App != nil || st.AppWrites != "on" {
		t.Fatalf("deploy: %+v", st)
	}
	r.k.Owner = ""
	if st := r.k.Status(); !strings.HasPrefix(st.AppWrites, "off: ") || !strings.Contains(st.AppWrites, "new_repo_owner") {
		t.Fatalf("no owner: %q", st.AppWrites)
	}
	f := newAppRig(t, false)
	if st := f.k.Status(); st.AppSource != "" || st.AppID != "" || st.AppWrites != "on" {
		t.Fatalf("none yet: %+v", st)
	}
	off := &Keeper{App: &github.App{}, Owner: "my-org", Off: "CODER_MAKER_KEY_SEAL is not set (the deploy generates it)"}
	off.Start()
	if st := off.Status(); st.AppWrites != "off: CODER_MAKER_KEY_SEAL is not set (the deploy generates it)" {
		t.Fatalf("no store: %q", st.AppWrites)
	}
}
