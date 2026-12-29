package github

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// signedBy says whether jwt carries an RS256 signature by pub.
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

// issuer is the JWT's iss claim, the App it speaks for; "" when it has
// none. (A stand-in server calls it, off the test's goroutine.)
func issuer(jwt string) string {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Iss string `json:"iss"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return ""
	}
	return claims.Iss
}

func TestApp_SetKeySignsWithTheNewKeyFromThenOn(t *testing.T) {
	a, _ := testKey(t)
	b, _ := testKey(t)
	app := &App{ID: "7", Key: a}
	first, err := app.JWT()
	if err != nil || !signedBy(first, &a.PublicKey) {
		t.Fatalf("before: %v", err)
	}
	app.SetKey(b)
	second, err := app.JWT()
	if err != nil || !signedBy(second, &b.PublicKey) || signedBy(second, &a.PublicKey) {
		t.Fatalf("after SetKey the JWT isn't signed by the new key: %v", err)
	}
	if app.CurrentKey() != b {
		t.Fatal("CurrentKey isn't the key just set")
	}
}

func TestApp_HasKeyFollowsSetKey(t *testing.T) {
	app := &App{ID: "7"}
	if app.HasKey() || app.CurrentKey() != nil {
		t.Fatal("an App made without a key has one")
	}
	if _, err := app.JWT(); err == nil {
		t.Fatal("a JWT without a key")
	}
	k, _ := testKey(t)
	app.SetKey(k)
	if !app.HasKey() {
		t.Fatal("no key after SetKey")
	}
	app.SetKey(nil)
	if app.HasKey() {
		t.Fatal("a key after SetKey(nil)")
	}
	if _, err := app.JWT(); err == nil {
		t.Fatal("a JWT after the key was taken away")
	}
}

// A key may change while a run or a new project is signing: run with
// -race (make check does).
func TestApp_SetKeyWhileSigning(t *testing.T) {
	k0, _ := testKey(t)
	k1, _ := testKey(t)
	k2, _ := testKey(t)
	app := &App{ID: "7", Key: k0}
	keys := []*rsa.PrivateKey{k1, k2}
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if _, err := app.JWT(); err != nil {
					t.Error(err)
				}
				_ = app.HasKey()
			}
		}()
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				app.SetKey(keys[(i+j)%2])
			}
		}(i)
	}
	wg.Wait()
}

// GitHub's recipe for the fingerprint it lists under an App's private
// keys: openssl rsa -in KEY.pem -pubout -outform DER | openssl sha256
// -binary | openssl base64.
func TestFingerprint_IsGitHubsRecipe(t *testing.T) {
	key, _ := testKey(t)
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	want := "SHA256:" + base64.StdEncoding.EncodeToString(sum[:])
	got := Fingerprint(key)
	if got != want {
		t.Fatalf("Fingerprint = %q, want %q", got, want)
	}
	if len(got) != len("SHA256:")+44 || !strings.HasSuffix(got, "=") {
		t.Fatalf("not padded base64 of 32 bytes: %q", got)
	}
	other, _ := testKey(t)
	if Fingerprint(other) == got {
		t.Fatal("two keys, one fingerprint")
	}
	if Fingerprint(nil) != "" {
		t.Fatal("a fingerprint for no key")
	}
}

func TestFingerprint_SameWhicheverFormTheKeyCameIn(t *testing.T) {
	key, pkcs1 := testKey(t)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	pkcs8 := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	b64 := base64.StdEncoding.EncodeToString([]byte(pkcs1))
	want := Fingerprint(key)
	for name, text := range map[string]string{"pkcs1": pkcs1, "pkcs8": pkcs8, "base64": b64} {
		k, err := ParseKey(text)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := Fingerprint(k); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// keyedGitHub answers GET /app for App 7 when the JWT names App 7 and is
// signed by one of its keys; anything else is GitHub's 401.
func keyedGitHub(t *testing.T, keys ...*rsa.PrivateKey) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwt := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		ok := false
		for _, k := range keys {
			if signedBy(jwt, &k.PublicKey) && issuer(jwt) == "7" {
				ok = true
			}
		}
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path != "/app":
			w.WriteHeader(404)
		case !ok:
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"message":"A JSON web token could not be decoded","status":"401"}`)
		default:
			_, _ = io.WriteString(w, `{"id":7,"slug":"scheff-maker","name":"Scheff maker","owner":{"login":"my-org","type":"Organization"}}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func TestIdentityWith_SignsWithTheGivenKeyAndLeavesTheAppsAlone(t *testing.T) {
	own, _ := testKey(t)
	pasted, _ := testKey(t)
	srv, seen := keyedGitHub(t, pasted)
	app := &App{ID: "7", Key: own, BaseURL: srv.URL}

	info, err := app.IdentityWith(context.Background(), pasted)
	if err != nil || info.ID != 7 || info.Slug != "scheff-maker" {
		t.Fatalf("a key GitHub takes: %+v %v", info, err)
	}
	if app.CurrentKey() != own {
		t.Fatal("IdentityWith changed the App's own key")
	}
	_, err = app.IdentityWith(context.Background(), own)
	if !Refused(err) {
		t.Fatalf("a key GitHub doesn't take: %v", err)
	}
	if _, err := app.IdentityWith(context.Background(), nil); err == nil {
		t.Fatal("asked GitHub with no key")
	}
	if len(*seen) != 2 || (*seen)[0] != "GET /app" {
		t.Fatalf("calls = %v, want two GET /app (none for the missing key)", *seen)
	}
}

func TestRefused_IsGitHubTurningTheJWTAway(t *testing.T) {
	if !Refused(&statusError{method: "GET", path: "/app", code: 401}) {
		t.Fatal("a 401")
	}
	for name, err := range map[string]error{
		"403":     &statusError{method: "GET", path: "/app", code: 403},
		"500":     &statusError{method: "GET", path: "/app", code: 500},
		"network": errors.New("dial tcp: connection refused"),
		"nil":     nil,
	} {
		if Refused(err) {
			t.Errorf("%s counted as GitHub refusing the key", name)
		}
	}
}
