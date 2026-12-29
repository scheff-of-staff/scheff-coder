package makerkey

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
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

const makerApp = `{"id":7,"slug":"scheff-maker","name":"Scheff maker","owner":{"login":"my-org","type":"Organization"},"html_url":"https://github.com/apps/scheff-maker"}`

func signedBy(jwt string, pub *rsa.PublicKey) bool {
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

func issuer(jwt string) string {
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

// fakeGitHub is App 7 on GitHub: GET /app answers for a JWT that names
// App 7 and is signed by one of its keys. Keys are added and deleted as
// on the App's settings page.
type fakeGitHub struct {
	mu    sync.Mutex
	keys  map[string]*rsa.PublicKey
	calls int
	down  bool
	srv   *httptest.Server
}

func newGitHub(t *testing.T, keys ...*rsa.PrivateKey) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{keys: map[string]*rsa.PublicKey{}}
	for _, k := range keys {
		g.add(k)
	}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.calls++
		w.Header().Set("Content-Type", "application/json")
		if g.down {
			w.WriteHeader(502)
			_, _ = io.WriteString(w, `{"message":"Server Error"}`)
			return
		}
		if r.URL.Path != "/app" {
			w.WriteHeader(404)
			return
		}
		jwt := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		for _, pub := range g.keys {
			if signedBy(jwt, pub) && issuer(jwt) == "7" {
				_, _ = io.WriteString(w, makerApp)
				return
			}
		}
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"message":"A JSON web token could not be decoded","status":"401"}`)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGitHub) add(k *rsa.PrivateKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.keys[github.Fingerprint(k)] = &k.PublicKey
}

func (g *fakeGitHub) revoke(k *rsa.PrivateKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.keys, github.Fingerprint(k))
}

func (g *fakeGitHub) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func (g *fakeGitHub) setDown(down bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.down = down
}

type rig struct {
	k    *Keeper
	s    *Store
	dir  string
	app  *github.App
	gh   *fakeGitHub
	now  time.Time
	logs *bytes.Buffer
}

// newRig is the maker App 7 with deploy as the deploy's key (nil for
// none), GitHub taking the keys in registered, and the store empty.
func newRig(t *testing.T, deploy *rsa.PrivateKey, registered ...*rsa.PrivateKey) *rig {
	t.Helper()
	r := &rig{gh: newGitHub(t, registered...), now: at, logs: &bytes.Buffer{}}
	r.s, r.dir = openStore(t)
	r.app = &github.App{ID: "7", InstallationID: "77", Key: deploy, BaseURL: r.gh.srv.URL}
	r.start(deploy)
	return r
}

// start makes the keeper afresh, as the service does when it starts.
func (r *rig) start(deploy *rsa.PrivateKey) {
	r.app.SetKey(deploy)
	r.k = &Keeper{App: r.app, Deploy: deploy, Store: r.s, Logger: slog.New(slog.NewJSONHandler(r.logs, nil)),
		Now: func() time.Time { return r.now }}
	r.k.Start()
}

var ctx = context.Background()

func (r *rig) replace(t *testing.T, k *rsa.PrivateKey) Result {
	t.Helper()
	res, err := r.k.Replace(ctx, Request{PEM: pemOf(k), By: "op@example.com", Confirm: github.Fingerprint(k)})
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	return res
}

func TestStart_TheDeploysKeyWhenNothingIsStored(t *testing.T) {
	deploy := newKey(t)
	r := newRig(t, deploy, deploy)
	st := r.k.Status()
	if st.Source != "deploy" || st.Fingerprint != github.Fingerprint(deploy) || st.Deploy != st.Fingerprint || st.Writes != "on" || st.Problem != "" {
		t.Fatalf("status = %+v", st)
	}
	none := newRig(t, nil)
	if st := none.k.Status(); st.Source != "" || st.Fingerprint != "" || none.app.HasKey() {
		t.Fatalf("no key anywhere: %+v", st)
	}
}

func TestStart_TheStoredKeyWinsOverTheDeploys(t *testing.T) {
	deploy, stored := newKey(t), newKey(t)
	r := newRig(t, deploy)
	box, _ := r.s.Seal("7", stored, at, "op@example.com")
	if err := r.s.Save(&Record{AppID: "7", Key: box}); err != nil {
		t.Fatal(err)
	}
	r.start(deploy)
	st := r.k.Status()
	if st.Source != "dashboard" || st.Fingerprint != github.Fingerprint(stored) || st.Deploy != github.Fingerprint(deploy) ||
		st.SetBy != "op@example.com" || st.SetAt != "2026-12-27T10:00:00Z" {
		t.Fatalf("status = %+v", st)
	}
	if !r.app.CurrentKey().Equal(stored) {
		t.Fatal("the App doesn't sign with the stored key")
	}
}

func TestStart_AStoredKeyForAnotherAppIsSetAside(t *testing.T) {
	deploy := newKey(t)
	r := newRig(t, deploy)
	box, _ := r.s.Seal("8", newKey(t), at, "op")
	if err := r.s.Save(&Record{AppID: "8", Key: box}); err != nil {
		t.Fatal(err)
	}
	r.start(deploy)
	st := r.k.Status()
	if st.Source != "deploy" || !r.app.CurrentKey().Equal(deploy) || !strings.Contains(st.Problem, "App 8") || !strings.Contains(st.Problem, "App 7") {
		t.Fatalf("status = %+v", st)
	}
}

func TestStart_AKeyThisSealCannotOpenIsSetAside(t *testing.T) {
	deploy := newKey(t)
	r := newRig(t, deploy)
	other, _ := Open(r.dir, otherSeal)
	box, _ := other.Seal("7", newKey(t), at, "op")
	if err := other.Save(&Record{AppID: "7", Key: box}); err != nil {
		t.Fatal(err)
	}
	r.start(deploy)
	st := r.k.Status()
	if st.Source != "deploy" || !r.app.CurrentKey().Equal(deploy) || !strings.Contains(st.Problem, "CODER_MAKER_KEY_SEAL") {
		t.Fatalf("status = %+v", st)
	}
}

func TestStart_AStoredKeyWithNoSealToOpenItIsSaidSo(t *testing.T) {
	s, dir := openStore(t)
	box, _ := s.Seal("7", newKey(t), at, "op")
	if err := s.Save(&Record{AppID: "7", Key: box}); err != nil {
		t.Fatal(err)
	}
	deploy := newKey(t)
	app := &github.App{ID: "7", Key: deploy}
	k := &Keeper{App: app, Deploy: deploy, Off: "CODER_MAKER_KEY_SEAL is not set", Dir: dir}
	k.Start()
	if st := k.Status(); st.Source != "deploy" || !app.CurrentKey().Equal(deploy) || !strings.Contains(st.Problem, "CODER_MAKER_KEY_SEAL") {
		t.Fatalf("status = %+v", st)
	}
}

func TestReplace_ADryRunAsksGitHubAndChangesNothing(t *testing.T) {
	deploy, fresh := newKey(t), newKey(t)
	r := newRig(t, deploy, deploy, fresh)
	res, err := r.k.Replace(ctx, Request{PEM: pemOf(fresh), By: "op@example.com", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed || res.Fingerprint != github.Fingerprint(fresh) || res.InUse != github.Fingerprint(deploy) || res.App.ID != 7 || res.App.Slug != "scheff-maker" {
		t.Fatalf("result = %+v", res)
	}
	if !r.app.CurrentKey().Equal(deploy) || r.gh.count() != 1 {
		t.Fatalf("a dry run changed the key, or asked GitHub %d times", r.gh.count())
	}
	if rec, _ := r.s.Load(); rec != nil {
		t.Fatalf("a dry run stored %+v", rec)
	}
}

func TestReplace_TakesOnlyTheFingerprintTheDryRunShowed(t *testing.T) {
	deploy, fresh := newKey(t), newKey(t)
	r := newRig(t, deploy, deploy, fresh)
	for _, confirm := range []string{"", github.Fingerprint(deploy), github.Fingerprint(newKey(t))} {
		_, err := r.k.Replace(ctx, Request{PEM: pemOf(fresh), By: "op", Confirm: confirm})
		if !errors.Is(err, ErrConfirm) {
			t.Fatalf("confirm %q: %v", confirm, err)
		}
	}
	if !r.app.CurrentKey().Equal(deploy) {
		t.Fatal("an unconfirmed key went in")
	}
	if rec, _ := r.s.Load(); rec != nil {
		t.Fatalf("stored %+v", rec)
	}
}

func TestReplace_PutsTheKeyInUseAtOnceSealedAndAudited(t *testing.T) {
	deploy, fresh := newKey(t), newKey(t)
	r := newRig(t, deploy, deploy, fresh)
	res := r.replace(t, fresh)
	if !res.Changed || res.InUse != github.Fingerprint(fresh) || res.Previous != github.Fingerprint(deploy) {
		t.Fatalf("result = %+v", res)
	}
	if !r.app.CurrentKey().Equal(fresh) {
		t.Fatal("the App doesn't sign with the new key")
	}
	rec, err := r.s.Load()
	if err != nil || rec == nil || rec.AppID != "7" || rec.Key.Fingerprint != github.Fingerprint(fresh) || rec.Previous != nil {
		t.Fatalf("record = %+v %v (the deploy's key isn't kept: the deploy has it)", rec, err)
	}
	st := r.k.Status()
	if st.Source != "dashboard" || st.SetBy != "op@example.com" || st.SetAt != "2026-12-27T10:00:00Z" || len(st.History) != 1 {
		t.Fatalf("status = %+v", st)
	}
	e := st.History[0]
	if e.Action != "replace" || e.By != "op@example.com" || e.App != "7" || e.Fingerprint != github.Fingerprint(fresh) || e.Previous != github.Fingerprint(deploy) || !e.OK {
		t.Fatalf("audit = %+v", e)
	}
	if !strings.Contains(r.logs.String(), `"msg":"coder.maker_key"`) || !strings.Contains(r.logs.String(), `"action":"replace"`) {
		t.Fatalf("no audit line in the log: %s", r.logs)
	}
	r.start(deploy)
	if st := r.k.Status(); st.Source != "dashboard" || !r.app.CurrentKey().Equal(fresh) {
		t.Fatalf("after a restart: %+v", st)
	}
}

func TestReplace_KeepsTheDashboardKeyItReplacedUntilGitHubRefusesIt(t *testing.T) {
	deploy, k1, k2 := newKey(t), newKey(t), newKey(t)
	r := newRig(t, deploy, deploy, k1, k2)
	r.replace(t, k1)
	if res := r.replace(t, k2); res.Previous != github.Fingerprint(k1) {
		t.Fatalf("previous = %q", res.Previous)
	}
	if st := r.k.Status(); st.Previous != github.Fingerprint(k1) {
		t.Fatalf("status = %+v", st)
	}

	held := r.k.CheckHeld(ctx)
	if len(held) != 2 || held[0].Role != "previous" || held[0].Fingerprint != github.Fingerprint(k1) || !held[0].Accepted ||
		held[1].Role != "deploy" || held[1].Fingerprint != github.Fingerprint(deploy) || !held[1].Accepted {
		t.Fatalf("held = %+v", held)
	}
	r.gh.revoke(k1)
	held = r.k.CheckHeld(ctx)
	if len(held) != 2 || held[0].Role != "previous" || held[0].Accepted || !held[0].Dropped || held[0].Err != "" {
		t.Fatalf("held after revoking = %+v", held)
	}
	if rec, _ := r.s.Load(); rec.Previous != nil || rec.Key.Fingerprint != github.Fingerprint(k2) {
		t.Fatalf("record = %+v", rec)
	}
	if st := r.k.Status(); st.Previous != "" || st.History[0].Action != "previous-revoked" || st.History[0].Fingerprint != github.Fingerprint(k1) {
		t.Fatalf("status = %+v", st)
	}
	if held = r.k.CheckHeld(ctx); len(held) != 1 || held[0].Role != "deploy" {
		t.Fatalf("held once dropped = %+v", held)
	}
}

func TestCheckHeld_SaysWhenGitHubNoLongerTakesTheDeploysKey(t *testing.T) {
	deploy, fresh := newKey(t), newKey(t)
	r := newRig(t, deploy, deploy, fresh)
	if held := r.k.CheckHeld(ctx); len(held) != 0 {
		t.Fatalf("the deploy's key is in use: nothing else is held, got %+v", held)
	}
	r.replace(t, fresh)
	r.gh.revoke(deploy)
	held := r.k.CheckHeld(ctx)
	if len(held) != 1 || held[0].Role != "deploy" || held[0].Accepted || held[0].Dropped || held[0].Err != "" {
		t.Fatalf("held = %+v (the deploy's key is the deploy's: never dropped)", held)
	}
	r.gh.setDown(true)
	if held = r.k.CheckHeld(ctx); len(held) != 1 || held[0].Accepted || held[0].Err == "" {
		t.Fatalf("GitHub down = %+v", held)
	}
}

func TestReplace_RefusesAKeyGitHubDoesNotTakeAndSaysSo(t *testing.T) {
	deploy, stranger := newKey(t), newKey(t)
	r := newRig(t, deploy, deploy)
	_, err := r.k.Replace(ctx, Request{PEM: pemOf(stranger), By: "op", DryRun: true})
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "App 7") {
		t.Fatalf("err = %v", err)
	}
	if !r.app.CurrentKey().Equal(deploy) {
		t.Fatal("the key changed")
	}
	h := r.k.Status().History
	if len(h) != 1 || h[0].Action != "refused" || h[0].OK || h[0].Fingerprint != github.Fingerprint(stranger) || h[0].Reason == "" {
		t.Fatalf("history = %+v", h)
	}
}

func TestReplace_RefusesWhatIsNotAKeyWithoutAskingGitHub(t *testing.T) {
	deploy := newKey(t)
	r := newRig(t, deploy, deploy)
	for _, text := range []string{"", "hello", "-----BEGIN RSA PRIVATE KEY-----\nnope\n-----END RSA PRIVATE KEY-----"} {
		if _, err := r.k.Replace(ctx, Request{PEM: text, By: "op", DryRun: true}); !errors.Is(err, ErrInput) {
			t.Fatalf("%q: %v", text, err)
		}
	}
	if _, err := r.k.Replace(ctx, Request{PEM: pemOf(newKey(t)), DryRun: true}); !errors.Is(err, ErrInput) {
		t.Fatalf("no one asked: %v", err)
	}
	if r.gh.count() != 0 {
		t.Fatalf("asked GitHub %d times", r.gh.count())
	}
}

func TestReplace_TheKeyInUseIsNothingToDo(t *testing.T) {
	deploy := newKey(t)
	r := newRig(t, deploy, deploy)
	if _, err := r.k.Replace(ctx, Request{PEM: pemOf(deploy), By: "op", DryRun: true}); !errors.Is(err, ErrNothing) {
		t.Fatalf("err = %v", err)
	}
}

func TestReplace_GitHubOutOfReachChangesNothing(t *testing.T) {
	deploy, fresh := newKey(t), newKey(t)
	r := newRig(t, deploy, deploy, fresh)
	r.gh.setDown(true)
	if _, err := r.k.Replace(ctx, Request{PEM: pemOf(fresh), By: "op", Confirm: github.Fingerprint(fresh)}); !errors.Is(err, ErrGitHub) {
		t.Fatalf("err = %v", err)
	}
	if !r.app.CurrentKey().Equal(deploy) {
		t.Fatal("the key changed")
	}
	if rec, _ := r.s.Load(); rec != nil {
		t.Fatalf("stored %+v", rec)
	}
}

func TestRemove_GoesBackToTheDeploysKey(t *testing.T) {
	deploy, fresh := newKey(t), newKey(t)
	r := newRig(t, deploy, deploy, fresh)
	if _, err := r.k.Remove("op@example.com", github.Fingerprint(deploy)); !errors.Is(err, ErrNothing) {
		t.Fatalf("the deploy's key in use: %v", err)
	}
	r.replace(t, fresh)
	for _, confirm := range []string{"", github.Fingerprint(deploy)} {
		if _, err := r.k.Remove("op@example.com", confirm); !errors.Is(err, ErrConfirm) {
			t.Fatalf("confirm %q: %v", confirm, err)
		}
	}
	if _, err := r.k.Remove("", github.Fingerprint(fresh)); !errors.Is(err, ErrInput) {
		t.Fatalf("no one asked: %v", err)
	}
	res, err := r.k.Remove("op@example.com", github.Fingerprint(fresh))
	if err != nil || !res.Changed || res.InUse != github.Fingerprint(deploy) || res.Previous != github.Fingerprint(fresh) {
		t.Fatalf("remove = %+v %v", res, err)
	}
	if !r.app.CurrentKey().Equal(deploy) {
		t.Fatal("the App doesn't sign with the deploy's key")
	}
	if _, err := os.Stat(filepath.Join(r.dir, RecordFile)); !os.IsNotExist(err) {
		t.Fatalf("maker.json is still there: %v", err)
	}
	st := r.k.Status()
	if st.Source != "deploy" || st.History[0].Action != "remove" || st.History[0].Fingerprint != github.Fingerprint(deploy) || st.History[0].Previous != github.Fingerprint(fresh) {
		t.Fatalf("status = %+v", st)
	}
}

func TestRemove_WithoutADeployKeyLeavesNone(t *testing.T) {
	fresh := newKey(t)
	r := newRig(t, nil, fresh)
	r.replace(t, fresh)
	if !r.app.HasKey() {
		t.Fatal("the pasted key isn't in use")
	}
	res, err := r.k.Remove("op", github.Fingerprint(fresh))
	if err != nil || res.InUse != "" || r.app.HasKey() || r.k.Status().Source != "" {
		t.Fatalf("remove = %+v %v", res, err)
	}
}

func TestRequests_AreLimitedPerHourEvenWhenRefused(t *testing.T) {
	deploy, fresh := newKey(t), newKey(t)
	r := newRig(t, deploy, deploy, fresh)
	r.k.Limit = 3
	for i := 0; i < 2; i++ {
		if _, err := r.k.Replace(ctx, Request{PEM: pemOf(fresh), By: "op", DryRun: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.k.Replace(ctx, Request{PEM: "not a key", By: "op", DryRun: true}); !errors.Is(err, ErrInput) {
		t.Fatal(err)
	}
	_, err := r.k.Replace(ctx, Request{PEM: pemOf(fresh), By: "op", DryRun: true})
	if !errors.Is(err, ErrBusy) || Wait(err) <= 0 || Wait(err) > time.Hour {
		t.Fatalf("the fourth: %v (wait %v)", err, Wait(err))
	}
	if _, err := r.k.Remove("op", "x"); !errors.Is(err, ErrBusy) {
		t.Fatalf("a remove past the limit: %v", err)
	}
	if r.gh.count() != 2 {
		t.Fatalf("asked GitHub %d times", r.gh.count())
	}
	r.now = r.now.Add(time.Hour + time.Minute)
	if _, err := r.k.Replace(ctx, Request{PEM: pemOf(fresh), By: "op", DryRun: true}); err != nil {
		t.Fatalf("an hour later: %v", err)
	}
}

func TestWrites_OffWithoutAStoreSayWhy(t *testing.T) {
	deploy := newKey(t)
	app := &github.App{ID: "7", InstallationID: "77", Key: deploy}
	k := &Keeper{App: app, Deploy: deploy, Off: "CODER_MAKER_KEY_SEAL is not set"}
	k.Start()
	st := k.Status()
	if st.Writes != "off: CODER_MAKER_KEY_SEAL is not set" || st.Source != "deploy" || st.Fingerprint != github.Fingerprint(deploy) {
		t.Fatalf("status = %+v", st)
	}
	if _, err := k.Replace(ctx, Request{PEM: pemOf(newKey(t)), By: "op", DryRun: true}); !errors.Is(err, ErrOff) || !strings.Contains(err.Error(), "CODER_MAKER_KEY_SEAL") {
		t.Fatalf("replace: %v", err)
	}
	if _, err := k.Remove("op", "x"); !errors.Is(err, ErrOff) {
		t.Fatalf("remove: %v", err)
	}
}

func TestKeys_NeverReachTheLogOrTheAudit(t *testing.T) {
	deploy, k1, k2 := newKey(t), newKey(t), newKey(t)
	r := newRig(t, deploy, deploy, k1)
	r.replace(t, k1)
	_, _ = r.k.Replace(ctx, Request{PEM: pemOf(k2), By: "op", DryRun: true})
	if _, err := r.k.Remove("op", github.Fingerprint(k1)); err != nil {
		t.Fatal(err)
	}
	audit, _ := os.ReadFile(filepath.Join(r.dir, AuditFile))
	for _, k := range []*rsa.PrivateKey{deploy, k1, k2} {
		if leaks(r.logs.String(), k) || leaks(string(audit), k) {
			t.Fatalf("a key reached the log or the audit:\n%s\n%s", r.logs, audit)
		}
	}
}
