package github

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
)

// conversionAnswer is GitHub's answer to a manifest code: the App it
// made, its private key, and the client and webhook secrets the service
// has no use for.
func conversionAnswer(pemText string) string {
	b, _ := json.Marshal(map[string]any{
		"id": 901, "slug": "my-org-maker", "node_id": "A_kwDO", "name": "my-org-maker",
		"owner":       map[string]any{"login": "my-org", "type": "Organization", "id": 5},
		"permissions": map[string]any{"administration": "write", "contents": "write", "metadata": "read"},
		"events":      []string{}, "html_url": "https://github.com/apps/my-org-maker",
		"client_id": "Iv1.client-id-789", "client_secret": "client-secret-value-123", "webhook_secret": "webhook-secret-value-456",
		"pem": pemText,
	})
	return string(b)
}

func TestConvert_TradesTheCodeForTheAppAndItsKeyWithoutSigningIn(t *testing.T) {
	key, pemText := testKey(t)
	srv, calls := fakeGitHub(t, 201, conversionAnswer(pemText))
	// A code needs no App id and no key: it is the credential.
	app := &App{BaseURL: srv.URL}
	conv, err := app.Convert(context.Background(), "a1b2c3d4e5")
	if err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("calls = %+v", *calls)
	}
	c := (*calls)[0]
	if c.method != "POST" || c.path != "/app-manifests/a1b2c3d4e5/conversions" || c.auth != "" || c.accept != "application/vnd.github+json" {
		t.Fatalf("call = %+v", c)
	}
	if conv.ID != 901 || conv.Slug != "my-org-maker" || conv.Name != "my-org-maker" || conv.Owner.Login != "my-org" || conv.Owner.Type != "Organization" ||
		conv.HTMLURL != "https://github.com/apps/my-org-maker" ||
		!maps.Equal(conv.Permissions, map[string]string{"administration": "write", "contents": "write", "metadata": "read"}) {
		t.Fatalf("conversion = %+v", conv)
	}
	parsed, err := ParseKey(conv.PEM)
	if err != nil || !parsed.Equal(key) {
		t.Fatalf("the key: %v", err)
	}
	// The client and webhook secrets in the same answer are never held.
	if s := fmt.Sprintf("%+v", conv); strings.Contains(s, "client-secret-value") || strings.Contains(s, "webhook-secret-value") || strings.Contains(s, "client-id-789") {
		t.Fatalf("a secret kept: %s", s)
	}
}

func TestConvert_TakesOnlyACodeShapedCode(t *testing.T) {
	srv, calls := fakeGitHub(t, 201, "{}")
	app := &App{BaseURL: srv.URL}
	for _, code := range []string{"", "../app", "a/b", "a b", "a?x=1", "ab%2F", strings.Repeat("a", 201)} {
		if _, err := app.Convert(context.Background(), code); err == nil {
			t.Errorf("%q taken", code)
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("GitHub was asked: %+v", *calls)
	}
}

func TestConvert_AnAnswerWithoutTheAppOrItsKeyIsAnError(t *testing.T) {
	_, pemText := testKey(t)
	for _, answer := range []string{`{}`, `{"id":901,"slug":"my-org-maker"}`, `{"slug":"my-org-maker","pem":` + fmt.Sprintf("%q", pemText) + `}`,
		`{"id":901,"pem":` + fmt.Sprintf("%q", pemText) + `}`, `not json`} {
		srv, _ := fakeGitHub(t, 201, answer)
		if _, err := (&App{BaseURL: srv.URL}).Convert(context.Background(), "a1b2c3"); err == nil {
			t.Errorf("%s: taken", answer)
		}
	}
}

func TestConvert_TheCodeNeverReachesAnError(t *testing.T) {
	srv, _ := fakeGitHub(t, 404, `{"message":"Not Found"}`)
	_, err := (&App{BaseURL: srv.URL}).Convert(context.Background(), "secretcode123")
	if err == nil || !IsNotFound(err) {
		t.Fatalf("an unknown code: %v", err)
	}
	if strings.Contains(err.Error(), "secretcode123") {
		t.Fatalf("the code in the error: %v", err)
	}
	// GitHub out of reach: the address in the error carries no code either.
	_, err = (&App{BaseURL: "http://127.0.0.1:1"}).Convert(context.Background(), "secretcode123")
	if err == nil || IsNotFound(err) || strings.Contains(err.Error(), "secretcode123") {
		t.Fatalf("out of reach: %v", err)
	}
	srv, _ = fakeGitHub(t, 500, `{"message":"echo secretcode123"}`)
	if _, err := (&App{BaseURL: srv.URL}).Convert(context.Background(), "secretcode123"); err == nil || strings.Contains(err.Error(), "secretcode123") {
		t.Fatalf("an answer that echoes it: %v", err)
	}
}

func TestMakerManifest_AsksForTheMakersPermissionsAndNothingMore(t *testing.T) {
	m := MakerManifest("my-org-maker", "https://dash.example/coding/setup/maker-app/created")
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Name        string `json:"name"`
		URL         string `json:"url"`
		Description string `json:"description"`
		Public      *bool  `json:"public"`
		Hook        struct {
			URL    string `json:"url"`
			Active *bool  `json:"active"`
		} `json:"hook_attributes"`
		Redirect string            `json:"redirect_url"`
		Perms    map[string]string `json:"default_permissions"`
		Events   []string          `json:"default_events"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Name != "my-org-maker" || got.URL != "https://github.com/scheff-of-staff/scheff-coder" || got.Description == "" ||
		got.Public == nil || *got.Public || got.Hook.Active == nil || *got.Hook.Active || got.Hook.URL == "" ||
		got.Redirect != "https://dash.example/coding/setup/maker-app/created" ||
		!maps.Equal(got.Perms, map[string]string{"administration": "write", "contents": "write", "metadata": "read"}) || got.Events == nil || len(got.Events) != 0 {
		t.Fatalf("manifest = %s", raw)
	}
	// No setup URL: GitHub sends nobody back after an installation, and
	// the service finds the installation itself. No user sign-in either.
	for _, field := range []string{"setup_url", "callback_urls", "request_oauth_on_install", "setup_on_update"} {
		if strings.Contains(string(raw), field) {
			t.Errorf("the manifest has %s: %s", field, raw)
		}
	}
	// The manifest's permissions are a copy: changing them changes no
	// other manifest.
	m["default_permissions"].(map[string]string)["members"] = "write"
	again, _ := json.Marshal(MakerManifest("x", "https://dash.example/r"))
	if strings.Contains(string(again), "members") {
		t.Fatalf("the permissions are shared: %s", again)
	}
	if !maps.Equal(MakerPermissions(), map[string]string{"administration": "write", "contents": "write", "metadata": "read"}) {
		t.Fatalf("MakerPermissions = %v", MakerPermissions())
	}
}

func TestOrgInstallation_AsksForTheOrganisationsInstallationAsTheApp(t *testing.T) {
	key, _ := testKey(t)
	srv, calls := fakeGitHub(t, 200, `{"id":9001,"account":{"login":"my-org","type":"Organization"},"repository_selection":"all","permissions":{"administration":"write"}}`)
	app := &App{ID: "901", Key: key, BaseURL: srv.URL}
	inst, err := app.OrgInstallation(context.Background(), "my-org")
	if err != nil {
		t.Fatal(err)
	}
	c := (*calls)[0]
	jwt := strings.TrimPrefix(c.auth, "Bearer ")
	if inst.ID != 9001 || inst.Account.Login != "my-org" || inst.RepositorySelection != "all" || c.method != "GET" || c.path != "/orgs/my-org/installation" ||
		issuer(jwt) != "901" || !signedBy(jwt, &key.PublicKey) {
		t.Fatalf("installation = %+v, call = %+v", inst, c)
	}
	if _, err := app.OrgInstallation(context.Background(), "../x"); err == nil || len(*calls) != 1 {
		t.Fatalf("not an owner: %v, %d calls", err, len(*calls))
	}
	srv, _ = fakeGitHub(t, 404, `{"message":"Not Found"}`)
	app.BaseURL = srv.URL
	if _, err := app.OrgInstallation(context.Background(), "my-org"); err == nil || !IsNotFound(err) {
		t.Fatalf("not installed: %v", err)
	}
}

func TestIdentityAs_SignsAsTheAppItNamesAndLeavesTheAppAlone(t *testing.T) {
	theirs, _ := testKey(t)
	own, _ := testKey(t)
	srv, calls := fakeGitHub(t, 200, `{"id":7,"slug":"old-maker"}`)
	app := &App{ID: "901", InstallationID: "9001", Key: own, BaseURL: srv.URL}
	info, err := app.IdentityAs(context.Background(), "7", theirs)
	if err != nil {
		t.Fatal(err)
	}
	jwt := strings.TrimPrefix((*calls)[0].auth, "Bearer ")
	if info.ID != 7 || (*calls)[0].path != "/app" || issuer(jwt) != "7" || !signedBy(jwt, &theirs.PublicKey) {
		t.Fatalf("info = %+v, jwt iss %q", info, issuer(jwt))
	}
	if id, inst := app.IDs(); id != "901" || inst != "9001" || !app.CurrentKey().Equal(own) {
		t.Fatalf("the App changed: %s %s", id, inst)
	}
	if _, err := app.IdentityAs(context.Background(), "", theirs); err == nil {
		t.Fatal("no App id taken")
	}
}

func TestIdentityAs_TakesOnlyAnIdOfDigits(t *testing.T) {
	key, _ := testKey(t)
	srv, calls := fakeGitHub(t, 200, `{"id":7,"slug":"old-maker"}`)
	app := &App{BaseURL: srv.URL}
	for _, bad := range []string{"7/../installation", "7?x=1", "seven", " 7", "-7"} {
		if _, err := app.IdentityAs(context.Background(), bad, key); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("GitHub asked: %+v", *calls)
	}
}

func TestSetApp_SwitchesTheIdTheInstallationAndTheKeyAtOnce(t *testing.T) {
	old, _ := testKey(t)
	made, _ := testKey(t)
	app := &App{ID: "7", InstallationID: "77", Key: old}
	app.SetApp("901", "", made)
	if id, inst := app.IDs(); id != "901" || inst != "" || !app.CurrentKey().Equal(made) {
		t.Fatalf("ids %s %s", id, inst)
	}
	jwt, err := app.JWT()
	if err != nil || issuer(jwt) != "901" || !signedBy(jwt, &made.PublicKey) {
		t.Fatalf("jwt: %v", err)
	}
	app.SetInstallation("9001")
	if id, inst := app.IDs(); id != "901" || inst != "9001" {
		t.Fatalf("after the installation: %s %s", id, inst)
	}
	app.SetApp("", "", nil)
	if id, inst := app.IDs(); id != "" || inst != "" || app.HasKey() {
		t.Fatalf("no App: %s %s", id, inst)
	}
	if _, err := app.JWT(); err == nil {
		t.Fatal("a JWT for no App")
	}
}

// Each JWT is one App's: its id with that App's key, never one App's id
// signed with the other's key, while the App is switched back and forth.
func TestSetApp_WhileSigningEachTokenIsOneAppsIdAndKey(t *testing.T) {
	k7, _ := testKey(t)
	k901, _ := testKey(t)
	app := &App{ID: "7", InstallationID: "77", Key: k7}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if i%2 == 0 {
				app.SetApp("901", "9001", k901)
			} else {
				app.SetApp("7", "77", k7)
			}
		}
	}()
	pubs := map[string]*rsa.PublicKey{"7": &k7.PublicKey, "901": &k901.PublicKey}
	for i := 0; i < 200; i++ {
		jwt, err := app.JWT()
		if err != nil {
			t.Fatal(err)
		}
		if pub := pubs[issuer(jwt)]; pub == nil || !signedBy(jwt, pub) {
			close(stop)
			wg.Wait()
			t.Fatalf("a JWT for App %q signed with the other App's key", issuer(jwt))
		}
	}
	close(stop)
	wg.Wait()
}

func TestMaker_MintsOnTheInstallationInUse(t *testing.T) {
	key, _ := testKey(t)
	srv, calls := fakeGitHub(t, 201, `{"token":"ghs_test","expires_at":"2030-01-01T00:00:00Z"}`)
	app := &App{BaseURL: srv.URL}
	m := &Maker{App: app, Owner: "my-org"}
	app.SetApp("901", "9001", key)
	if _, err := m.RepoExists(context.Background(), "new-thing"); err != nil {
		t.Fatal(err)
	}
	if (*calls)[0].path != "/app/installations/9001/access_tokens" {
		t.Fatalf("calls = %+v", *calls)
	}
	app.SetApp("901", "", key)
	if _, err := m.RepoExists(context.Background(), "new-thing"); err == nil {
		t.Fatal("a token without an installation")
	}
}

func TestAppPages_AreGitHubsForTheOwnerAndTheSlug(t *testing.T) {
	if got := InstallURL("my-org-maker"); got != "https://github.com/apps/my-org-maker/installations/new" {
		t.Errorf("install: %s", got)
	}
	if got := AppSettingsURL("my-org", "Organization", "my-org-maker"); got != "https://github.com/organizations/my-org/settings/apps/my-org-maker" {
		t.Errorf("an organisation's: %s", got)
	}
	if got := AppSettingsURL("someone", "User", "their-app"); got != "https://github.com/settings/apps/their-app" {
		t.Errorf("an account's: %s", got)
	}
	for _, bad := range [][3]string{{"", "Organization", "x"}, {"my-org", "Organization", ""}, {"my-org", "Organization", "../x"}} {
		if got := AppSettingsURL(bad[0], bad[1], bad[2]); got != "" {
			t.Errorf("%v: %s", bad, got)
		}
	}
	if InstallURL("../x") != "" || InstallURL("") != "" {
		t.Error("an install page for no slug")
	}
	if got := NewAppURL("my-org"); got != "https://github.com/organizations/my-org/settings/apps/new" {
		t.Errorf("new: %s", got)
	}
	if NewAppURL("my org") != "" {
		t.Error("a new-App page for no owner")
	}
}
