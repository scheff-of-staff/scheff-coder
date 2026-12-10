package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	return key, pemText
}

func TestParseKey_AcceptsTheFormsASecretStoreDelivers(t *testing.T) {
	key, pkcs1 := testKey(t)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	pkcs8 := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	for name, text := range map[string]string{
		"pkcs1":         pkcs1,
		"pkcs8":         pkcs8,
		"escaped lines": strings.ReplaceAll(pkcs1, "\n", `\n`),
		"base64":        base64.StdEncoding.EncodeToString([]byte(pkcs1)),
		"padded":        "  \n" + pkcs1 + "\n\n",
	} {
		got, err := ParseKey(text)
		if err != nil || got.N.Cmp(key.N) != 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, text := range map[string]string{"empty": "", "garbage": "not a key", "wrong block": "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"} {
		if _, err := ParseKey(text); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestJWT_SignedForTheAppWithAShortLife(t *testing.T) {
	key, _ := testKey(t)
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	app := &App{ID: "4242", InstallationID: "99", Key: key, Now: func() time.Time { return now }}
	tok, err := app.JWT()
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt = %q", tok)
	}
	var header map[string]string
	hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
	_ = json.Unmarshal(hb, &header)
	if header["alg"] != "RS256" || header["typ"] != "JWT" {
		t.Errorf("header = %v", header)
	}
	var claims struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	pb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	_ = json.Unmarshal(pb, &claims)
	if claims.Iss != "4242" || claims.Iat != now.Unix()-60 || claims.Exp != now.Unix()+9*60 {
		t.Errorf("claims = %+v", claims)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("signature: %v", err)
	}
	if _, err := (&App{ID: "1"}).JWT(); err == nil {
		t.Error("an app without a key signed")
	}
}

type call struct {
	method, path, auth, accept, agent string
	body                              map[string]any
}

func fakeGitHub(t *testing.T, status int, answer string) (*httptest.Server, *[]call) {
	t.Helper()
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := call{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), accept: r.Header.Get("Accept"), agent: r.Header.Get("User-Agent")}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			_ = json.Unmarshal(b, &c.body)
		}
		calls = append(calls, c)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestInstallationToken_ScopedToTheRepository(t *testing.T) {
	key, _ := testKey(t)
	srv, calls := fakeGitHub(t, 201, `{"token":"ghs_secret","expires_at":"2026-12-07T11:00:00Z"}`)
	app := &App{ID: "4242", InstallationID: "99", Key: key, BaseURL: srv.URL}
	tok, err := app.InstallationToken(context.Background(), "scheff-of-staff/scheff-reader")
	if err != nil || tok.Value != "ghs_secret" || tok.ExpiresAt.Hour() != 11 {
		t.Fatalf("token = %+v %v", tok, err)
	}
	c := (*calls)[0]
	if c.method != "POST" || c.path != "/app/installations/99/access_tokens" || !strings.HasPrefix(c.auth, "Bearer ey") || c.accept != "application/vnd.github+json" || c.agent == "" {
		t.Fatalf("call = %+v", c)
	}
	if repos, _ := c.body["repositories"].([]any); len(repos) != 1 || repos[0] != "scheff-reader" {
		t.Errorf("repositories = %v", c.body["repositories"])
	}
	perms, _ := c.body["permissions"].(map[string]any)
	if perms["contents"] != "write" || perms["pull_requests"] != "write" || perms["metadata"] != "read" || len(perms) != 3 {
		t.Errorf("permissions = %v", perms)
	}
	if _, err := app.InstallationToken(context.Background(), "nope"); err == nil {
		t.Error("a bare repository name was accepted")
	}
}

func TestCreateDraftPR(t *testing.T) {
	key, _ := testKey(t)
	srv, calls := fakeGitHub(t, 201, `{"number":7,"html_url":"https://github.com/scheff-of-staff/scheff-reader/pull/7","draft":true}`)
	app := &App{ID: "4242", InstallationID: "99", Key: key, BaseURL: srv.URL}
	pr, err := app.CreateDraftPR(context.Background(), "ghs_secret", "scheff-of-staff/scheff-reader",
		PullRequest{Title: "Reader: Undo on a collapsed card", Head: "coder/reader-undo", Base: "main", Body: "Summary…"})
	if err != nil || pr.Number != 7 || !strings.HasSuffix(pr.URL, "/pull/7") {
		t.Fatalf("pr = %+v %v", pr, err)
	}
	c := (*calls)[0]
	if c.method != "POST" || c.path != "/repos/scheff-of-staff/scheff-reader/pulls" || c.auth != "Bearer ghs_secret" {
		t.Fatalf("call = %+v", c)
	}
	if c.body["draft"] != true || c.body["head"] != "coder/reader-undo" || c.body["base"] != "main" || c.body["title"] != "Reader: Undo on a collapsed card" || c.body["body"] != "Summary…" {
		t.Errorf("body = %v", c.body)
	}
	if _, err := app.CreateDraftPR(context.Background(), "ghs_secret", "scheff-of-staff/scheff-reader", PullRequest{Title: "x", Head: "main", Base: "main"}); err == nil {
		t.Error("a head outside coder/ was accepted")
	}
}

func TestErrorsCarryTheStatusNotTheToken(t *testing.T) {
	key, _ := testKey(t)
	srv, _ := fakeGitHub(t, 422, `{"message":"Validation Failed","token":"ghs_secret"}`)
	app := &App{ID: "4242", InstallationID: "99", Key: key, BaseURL: srv.URL}
	_, err := app.CreateDraftPR(context.Background(), "ghs_secret", "o/r", PullRequest{Title: "x", Head: "coder/x", Base: "main"})
	if err == nil || !strings.Contains(err.Error(), "422") || strings.Contains(err.Error(), "ghs_secret") {
		t.Fatalf("err = %v", err)
	}
	_, err = app.InstallationToken(context.Background(), "o/r")
	if err == nil || !strings.Contains(err.Error(), "422") || strings.Contains(err.Error(), "ghs_secret") {
		t.Fatalf("token err = %v", err)
	}
}

func TestAuthHeader(t *testing.T) {
	h := AuthHeader("ghs_secret")
	want := "AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs_secret"))
	if h != want {
		t.Fatalf("header = %q", h)
	}
}

// The service's clones (the source it hands the sandbox, the clone it
// applies the sandbox's bundle to) use a token that can only read the one
// repository.
func TestReadToken_OnlyReadsTheRepository(t *testing.T) {
	key, _ := testKey(t)
	srv, calls := fakeGitHub(t, 201, `{"token":"ghs_read","expires_at":"2026-12-07T11:00:00Z"}`)
	app := &App{ID: "4242", InstallationID: "99", Key: key, BaseURL: srv.URL}
	tok, err := app.ReadToken(context.Background(), "scheff-of-staff/scheff-reader")
	if err != nil || tok.Value != "ghs_read" {
		t.Fatalf("token = %+v %v", tok, err)
	}
	c := (*calls)[0]
	if c.method != "POST" || c.path != "/app/installations/99/access_tokens" {
		t.Fatalf("call = %+v", c)
	}
	if repos, _ := c.body["repositories"].([]any); len(repos) != 1 || repos[0] != "scheff-reader" {
		t.Errorf("repositories = %v", c.body["repositories"])
	}
	perms, _ := c.body["permissions"].(map[string]any)
	if perms["contents"] != "read" || perms["metadata"] != "read" || len(perms) != 2 {
		t.Errorf("permissions = %v", perms)
	}
	if _, err := app.ReadToken(context.Background(), "not a repo"); err == nil {
		t.Error("a malformed repository was accepted")
	}
}

func TestParseInstallations(t *testing.T) {
	got, err := ParseInstallations(" scheff-of-staff=77, Example-Org=88 ,")
	if err != nil || len(got) != 2 || got["scheff-of-staff"] != "77" || got["example-org"] != "88" {
		t.Fatalf("parsed = %v %v", got, err)
	}
	if got, err := ParseInstallations(""); err != nil || len(got) != 0 {
		t.Errorf("empty = %v %v", got, err)
	}
	for _, bad := range []string{"scheff-of-staff", "scheff-of-staff=", "=77", "scheff-of-staff=7a", "-bad=1", "a/b=1", "x=1,X=2"} {
		if _, err := ParseInstallations(bad); err == nil {
			t.Errorf("%q: accepted", bad)
		}
	}
}

// One App, installed on each owner: a repository's tokens come from its
// owner's installation; InstallationID serves an owner not listed.
func TestTokens_ComeFromTheOwnersInstallation(t *testing.T) {
	key, _ := testKey(t)
	srv, calls := fakeGitHub(t, 201, `{"token":"ghs_x","expires_at":"2026-12-07T11:00:00Z"}`)
	app := &App{ID: "4242", Installations: map[string]string{"scheff-of-staff": "77", "example-org": "88"}, Key: key, BaseURL: srv.URL}
	ctx := context.Background()
	if _, err := app.ReadToken(ctx, "Example-Org/game"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.InstallationToken(ctx, "scheff-of-staff/scheff-reader"); err != nil {
		t.Fatal(err)
	}
	if got := []string{(*calls)[0].path, (*calls)[1].path}; got[0] != "/app/installations/88/access_tokens" || got[1] != "/app/installations/77/access_tokens" {
		t.Errorf("paths = %v", got)
	}
	_, err := app.ReadToken(ctx, "someone-else/repo")
	if err == nil || !strings.Contains(err.Error(), "someone-else") || !strings.Contains(err.Error(), "CODER_GITHUB_INSTALLATIONS") {
		t.Errorf("an owner without an installation = %v", err)
	}
	if len(*calls) != 2 {
		t.Error("GitHub was asked for an owner without an installation")
	}
	app.InstallationID = "99"
	if _, err := app.ReadToken(ctx, "someone-else/repo"); err != nil || (*calls)[2].path != "/app/installations/99/access_tokens" {
		t.Errorf("the default installation: %v %v", err, (*calls)[2].path)
	}
}

// Where a repository has no draft pull requests, the pull request opens
// as an ordinary one and says so; any other refusal is an error.
func TestCreateDraftPR_FallsBackWhereDraftsArentAvailable(t *testing.T) {
	key, _ := testKey(t)
	var bodies []map[string]any
	answer := `{"message":"Validation Failed","errors":[{"message":"Draft pull requests are not supported in this repository."}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		w.Header().Set("Content-Type", "application/json")
		if b["draft"] == true {
			w.WriteHeader(422)
			_, _ = io.WriteString(w, answer)
			return
		}
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"number":3,"html_url":"https://github.test/o/r/pull/3"}`)
	}))
	defer srv.Close()
	app := &App{ID: "4242", InstallationID: "99", Key: key, BaseURL: srv.URL}
	pr := PullRequest{Title: "x", Head: "coder/x", Base: "main", Body: "b"}
	c, err := app.CreateDraftPR(context.Background(), "ghs_secret", "o/r", pr)
	if err != nil || c.Number != 3 || c.Draft {
		t.Fatalf("created = %+v %v", c, err)
	}
	if len(bodies) != 2 || bodies[0]["draft"] != true || bodies[1]["draft"] != false {
		t.Fatalf("bodies = %v", bodies)
	}
	answer = `{"message":"Validation Failed","errors":[{"message":"A pull request already exists for o:coder/x."}]}`
	bodies = nil
	if _, err := app.CreateDraftPR(context.Background(), "ghs_secret", "o/r", pr); err == nil || len(bodies) != 1 {
		t.Errorf("another refusal: %v after %d calls", err, len(bodies))
	}
}
