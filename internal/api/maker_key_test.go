package api

import (
	"bytes"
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
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/scheff-of-staff/scheff-coder/internal/github"
	"github.com/scheff-of-staff/scheff-coder/internal/makerkey"
)

func rsaKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func pemText(k *rsa.PrivateKey) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}

func jwtSignedBy(jwt string, pub *rsa.PublicKey) bool {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iss string `json:"iss"`
	}
	if json.Unmarshal(raw, &c) != nil || c.Iss != "7" {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	return rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) == nil
}

// keyGitHub is the maker App 7 on GitHub, for the key routes: it answers
// /app and its installation 77 for a JWT signed by one of its keys.
type keyGitHub struct {
	mu   sync.Mutex
	keys map[string]*rsa.PublicKey
	down bool
}

func (g *keyGitHub) revoke(k *rsa.PrivateKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.keys, github.Fingerprint(k))
}

func (g *keyGitHub) setDown(down bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.down = down
}

func (g *keyGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if g.down {
		w.WriteHeader(502)
		return
	}
	jwt := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	ok := false
	for _, pub := range g.keys {
		ok = ok || jwtSignedBy(jwt, pub)
	}
	switch {
	case !ok:
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"message":"A JSON web token could not be decoded"}`)
	case r.URL.Path == "/app":
		_, _ = io.WriteString(w, goodApp)
	case r.URL.Path == "/app/installations/77":
		_, _ = io.WriteString(w, goodInst)
	default:
		w.WriteHeader(404)
	}
}

// withKeys gives the harness new projects whose maker App has deploy as
// the deploy's key (nil for none), a key store, and GitHub taking the
// keys in registered.
func withKeys(t *testing.T, h *harness, deploy *rsa.PrivateKey, registered ...*rsa.PrivateKey) (*keyGitHub, *makerkey.Keeper) {
	t.Helper()
	withProjects(t, h)
	g := &keyGitHub{keys: map[string]*rsa.PublicKey{}}
	for _, k := range registered {
		g.keys[github.Fingerprint(k)] = &k.PublicKey
	}
	srv := httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(srv.Close)
	app := h.svc.Projects.Maker.App
	app.BaseURL = srv.URL
	app.SetKey(deploy)
	store, err := makerkey.Open(t.TempDir(), strings.Repeat("seal-for-tests-", 4))
	if err != nil {
		t.Fatal(err)
	}
	k := &makerkey.Keeper{App: app, Deploy: deploy, Store: store, Logger: h.svc.Logger, Now: h.svc.Now}
	k.Start()
	h.svc.Keys = k
	h.svc.Dashboard = "dash-token"
	h.reregister()
	return g, k
}

// doAs is do with the operator's login on the request, as the dashboard
// sends it.
func (h *harness) doAs(method, path, token, operator string, body any) (*httptest.ResponseRecorder, map[string]any) {
	var buf bytes.Buffer
	if s, ok := body.(string); ok {
		buf.WriteString(s)
	} else if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	if token != "" {
		req.Header.Set("X-Coder-Token", token)
	}
	if operator != "" {
		req.Header.Set(OperatorHeader, operator)
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

const op = "op@example.com"

func errText(out map[string]any) string {
	s, _ := out["error"].(string)
	return s
}

func noKeyIn(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if body := rec.Body.String(); strings.Contains(body, "PRIVATE KEY") {
		t.Fatalf("a key in the answer: %s", body)
	}
}

func TestMakerKey_TakesOnlyTheDashboardsTokenWithTheOperatorsLogin(t *testing.T) {
	h := newHarness(t, nil)
	deploy, fresh := rsaKey(t), rsaKey(t)
	withKeys(t, h, deploy, deploy, fresh)
	body := map[string]any{"pem": pemText(fresh), "dry_run": true}
	if rec, _ := h.doAs("POST", "/maker/key", "", op, body); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	if rec, out := h.doAs("POST", "/maker/key", "svc-token", op, body); rec.Code != 403 || !strings.Contains(errText(out), "dashboard") {
		t.Fatalf("the service's token: %d %v", rec.Code, out)
	}
	if rec, _ := h.doAs("DELETE", "/maker/key", "svc-token", op, map[string]any{"confirm": "x"}); rec.Code != 403 {
		t.Fatalf("the service's token, DELETE: %d", rec.Code)
	}
	for _, who := range []string{"", "two words", "tab\there", "line\nbreak", strings.Repeat("a", 300)} {
		if rec, out := h.doAs("POST", "/maker/key", "dash-token", who, body); rec.Code != 400 || !strings.Contains(errText(out), OperatorHeader) {
			t.Fatalf("operator %q: %d %v", who, rec.Code, out)
		}
	}
	if rec, out := h.doAs("POST", "/maker/key", "dash-token", op, body); rec.Code != 200 || out["fingerprint"] != github.Fingerprint(fresh) {
		t.Fatalf("the dashboard's token: %d %v", rec.Code, out)
	}
}

func TestMakerKey_OffSaysWhy(t *testing.T) {
	h := newHarness(t, nil)
	h.svc.Dashboard = "dash-token"
	h.reregister()
	rec, out := h.doAs("POST", "/maker/key", "dash-token", op, map[string]any{"pem": "x", "dry_run": true})
	if rec.Code != 503 || !strings.Contains(errText(out), "not configured") {
		t.Fatalf("no maker App: %d %v", rec.Code, out)
	}
	if _, out := h.do("GET", "/maker", "dash-token", nil); out["key_writes"] != "off: the maker App is not configured" {
		t.Fatalf("GET /maker with no maker App: %v", out)
	}

	withProjects(t, h)
	app := h.svc.Projects.Maker.App
	h.svc.Keys = &makerkey.Keeper{App: app, Deploy: app.CurrentKey(), Off: "CODER_MAKER_KEY_SEAL is not set", Logger: h.svc.Logger}
	h.svc.Keys.Start()
	h.reregister()
	rec, out = h.doAs("POST", "/maker/key", "dash-token", op, map[string]any{"pem": "x", "dry_run": true})
	if rec.Code != 503 || !strings.Contains(errText(out), "CODER_MAKER_KEY_SEAL") {
		t.Fatalf("no seal: %d %v", rec.Code, out)
	}
	if _, out := h.do("GET", "/maker", "dash-token", nil); out["key_writes"] != "off: CODER_MAKER_KEY_SEAL is not set" || out["key_source"] != "deploy" || out["on"] != true {
		t.Fatalf("GET /maker with no seal: %v", out)
	}

	h.svc.Dashboard = ""
	h.reregister()
	if rec, out := h.doAs("POST", "/maker/key", "dash-token", op, map[string]any{"pem": "x", "dry_run": true}); rec.Code != 503 || !strings.Contains(errText(out), "CODER_DASHBOARD_TOKEN") {
		t.Fatalf("no dashboard token configured: %d %v", rec.Code, out)
	}
}

func TestMakerKey_ADryRunFirstThenTheKeyGoesInAtOnce(t *testing.T) {
	h := newHarness(t, nil)
	deploy, fresh := rsaKey(t), rsaKey(t)
	withKeys(t, h, deploy, deploy, fresh)

	rec, out := h.doAs("POST", "/maker/key", "dash-token", op, map[string]any{"pem": pemText(fresh), "dry_run": true})
	if rec.Code != 200 || out["changed"] != false || out["dry_run"] != true || out["fingerprint"] != github.Fingerprint(fresh) || out["in_use"] != github.Fingerprint(deploy) {
		t.Fatalf("dry run: %d %v", rec.Code, out)
	}
	app, _ := out["app"].(map[string]any)
	if app["id"] != 7.0 || app["slug"] != "scheff-maker" || app["settings_url"] != "https://github.com/organizations/my-org/settings/apps/scheff-maker" {
		t.Fatalf("app = %v", app)
	}
	noKeyIn(t, rec)

	rec, out = h.doAs("POST", "/maker/key", "dash-token", op, map[string]any{"pem": pemText(fresh), "confirm": github.Fingerprint(fresh)})
	if rec.Code != 200 || out["changed"] != true || out["in_use"] != github.Fingerprint(fresh) || out["previous"] != github.Fingerprint(deploy) {
		t.Fatalf("use: %d %v", rec.Code, out)
	}
	noKeyIn(t, rec)

	rec, out = h.do("GET", "/maker", "dash-token", nil)
	if out["key_source"] != "dashboard" || out["fingerprint"] != github.Fingerprint(fresh) || out["key_set_by"] != op || out["key_set_at"] != "2026-12-07T12:00:00Z" ||
		out["deploy_fingerprint"] != github.Fingerprint(deploy) || out["key_writes"] != "on" || out["on"] != true || out["key"] != "set" {
		t.Fatalf("GET /maker: %v", out)
	}
	hist, _ := out["history"].([]any)
	if len(hist) != 1 {
		t.Fatalf("history = %v", out["history"])
	}
	if e, _ := hist[0].(map[string]any); e["action"] != "replace" || e["by"] != op || e["fingerprint"] != github.Fingerprint(fresh) || e["ok"] != true {
		t.Fatalf("history[0] = %v", e)
	}
	noKeyIn(t, rec)
}

func TestMakerKey_EachRefusalHasItsCode(t *testing.T) {
	h := newHarness(t, nil)
	deploy, fresh, stranger := rsaKey(t), rsaKey(t), rsaKey(t)
	g, k := withKeys(t, h, deploy, deploy, fresh)
	post := func(body any) (int, string) {
		rec, out := h.doAs("POST", "/maker/key", "dash-token", op, body)
		return rec.Code, errText(out)
	}
	if code, msg := post(map[string]any{"pem": "hello", "dry_run": true}); code != 400 || msg == "" {
		t.Fatalf("not a key: %d %q", code, msg)
	}
	if code, _ := post(`{"pem":"x","dry_run":true,"extra":1}`); code != 400 {
		t.Fatalf("an unknown field: %d", code)
	}
	if code, _ := post(map[string]any{"pem": strings.Repeat("A", 17<<10), "dry_run": true}); code != 400 {
		t.Fatalf("a body past 16 KB: %d", code)
	}
	if code, msg := post(map[string]any{"pem": pemText(fresh), "confirm": github.Fingerprint(stranger)}); code != 409 || !strings.Contains(msg, "fingerprint") {
		t.Fatalf("another fingerprint: %d %q", code, msg)
	}
	if code, msg := post(map[string]any{"pem": pemText(stranger), "dry_run": true}); code != 422 || !strings.Contains(msg, "App 7") {
		t.Fatalf("a key GitHub doesn't take: %d %q", code, msg)
	}
	if code, _ := post(map[string]any{"pem": pemText(deploy), "dry_run": true}); code != 409 {
		t.Fatalf("the key in use: %d", code)
	}
	g.setDown(true)
	if code, _ := post(map[string]any{"pem": pemText(fresh), "dry_run": true}); code != 502 {
		t.Fatalf("GitHub out of reach: %d", code)
	}
	g.setDown(false)
	k.Limit = 1
	rec, out := h.doAs("POST", "/maker/key", "dash-token", op, map[string]any{"pem": pemText(fresh), "dry_run": true})
	if rec.Code != 429 || errText(out) == "" {
		t.Fatalf("past the limit: %d %v", rec.Code, out)
	}
	if s, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || s <= 0 || s > 3600 {
		t.Fatalf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}
}

func TestMakerKey_DeleteGoesBackToTheDeploysKey(t *testing.T) {
	h := newHarness(t, nil)
	deploy, fresh := rsaKey(t), rsaKey(t)
	withKeys(t, h, deploy, deploy, fresh)
	if rec, _ := h.doAs("DELETE", "/maker/key", "dash-token", op, map[string]any{"confirm": github.Fingerprint(deploy)}); rec.Code != 409 {
		t.Fatalf("the deploy's key in use: %d", rec.Code)
	}
	if rec, out := h.doAs("POST", "/maker/key", "dash-token", op, map[string]any{"pem": pemText(fresh), "confirm": github.Fingerprint(fresh)}); rec.Code != 200 {
		t.Fatalf("use: %d %v", rec.Code, out)
	}
	if rec, _ := h.doAs("DELETE", "/maker/key", "dash-token", op, map[string]any{"confirm": github.Fingerprint(deploy)}); rec.Code != 409 {
		t.Fatalf("the wrong fingerprint: %d", rec.Code)
	}
	rec, out := h.doAs("DELETE", "/maker/key", "dash-token", op, map[string]any{"confirm": github.Fingerprint(fresh)})
	if rec.Code != 200 || out["changed"] != true || out["in_use"] != github.Fingerprint(deploy) || out["previous"] != github.Fingerprint(fresh) {
		t.Fatalf("delete: %d %v", rec.Code, out)
	}
	if _, out := h.do("GET", "/maker", "dash-token", nil); out["key_source"] != "deploy" || out["fingerprint"] != github.Fingerprint(deploy) {
		t.Fatalf("GET /maker: %v", out)
	}
}

func TestMakerKey_AMakerAppWithoutAKeyIsOffUntilOneArrives(t *testing.T) {
	h := newHarness(t, nil)
	fresh := rsaKey(t)
	withKeys(t, h, nil, fresh)
	if _, out := h.do("GET", "/healthz", "", nil); !strings.HasPrefix(out["projects"].(string), "off: the maker App has no key") {
		t.Fatalf("healthz: %v", out["projects"])
	}
	if rec, out := h.do("POST", "/projects", "dash-token", projectBody()); rec.Code != 503 || !strings.Contains(errText(out), "no key") {
		t.Fatalf("POST /projects: %d %v", rec.Code, out)
	}
	_, out := h.do("GET", "/maker", "dash-token", nil)
	if out["on"] != false || !strings.Contains(out["off"].(string), "no key") || out["app_id"] != "7" || out["key_writes"] != "on" || out["key_source"] != "" || out["key"] != "" {
		t.Fatalf("GET /maker: %v", out)
	}
	if rec, _ := h.do("POST", "/maker/check", "dash-token", nil); rec.Code != 503 {
		t.Fatalf("POST /maker/check: %d", rec.Code)
	}
	for _, body := range []map[string]any{{"pem": pemText(fresh), "dry_run": true}, {"pem": pemText(fresh), "confirm": github.Fingerprint(fresh)}} {
		if rec, out := h.doAs("POST", "/maker/key", "dash-token", op, body); rec.Code != 200 {
			t.Fatalf("upload: %d %v", rec.Code, out)
		}
	}
	if _, out := h.do("GET", "/healthz", "", nil); out["projects"] != "on" {
		t.Fatalf("healthz after the key: %v", out["projects"])
	}
	if _, out := h.do("GET", "/maker", "dash-token", nil); out["on"] != true || out["key"] != "set" || out["key_source"] != "dashboard" {
		t.Fatalf("GET /maker after the key: %v", out)
	}
}

func TestMakerCheck_SaysWhetherGitHubStillTakesTheKeysTheServiceHolds(t *testing.T) {
	h := newHarness(t, nil)
	deploy, fresh := rsaKey(t), rsaKey(t)
	g, _ := withKeys(t, h, deploy, deploy, fresh)
	rec, out := h.do("POST", "/maker/check", "dash-token", nil)
	if held, _ := out["held"].([]any); rec.Code != 200 || out["ok"] != true || len(held) != 0 {
		t.Fatalf("the deploy's key in use: %d %v", rec.Code, out)
	}
	if rec, out := h.doAs("POST", "/maker/key", "dash-token", op, map[string]any{"pem": pemText(fresh), "confirm": github.Fingerprint(fresh)}); rec.Code != 200 {
		t.Fatalf("use: %d %v", rec.Code, out)
	}
	heldOf := func(out map[string]any) map[string]any {
		t.Helper()
		held, _ := out["held"].([]any)
		if len(held) != 1 {
			t.Fatalf("held = %v", out["held"])
		}
		e, _ := held[0].(map[string]any)
		return e
	}
	rec, out = h.do("POST", "/maker/check", "dash-token", nil)
	if e := heldOf(out); rec.Code != 200 || e["role"] != "deploy" || e["fingerprint"] != github.Fingerprint(deploy) || e["accepted"] != true {
		t.Fatalf("check: %d %v", rec.Code, out)
	}
	g.revoke(deploy)
	rec, out = h.do("POST", "/maker/check", "dash-token", nil)
	if e := heldOf(out); rec.Code != 200 || e["accepted"] != false || out["ok"] != true {
		t.Fatalf("the deploy's key revoked: %d %v", rec.Code, out)
	}
	g.revoke(fresh)
	rec, out = h.do("POST", "/maker/check", "dash-token", nil)
	if e := heldOf(out); rec.Code != 502 || e["role"] != "deploy" || e["accepted"] != false {
		t.Fatalf("the key in use revoked too: %d %v", rec.Code, out)
	}
}
