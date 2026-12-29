package makerkey

import (
	"bufio"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/github"
)

// testSeal stands in for CODER_MAKER_KEY_SEAL (the deploy generates 48
// hex characters); another is another seal.
var (
	testSeal  = strings.Repeat("seal-for-tests-", 4)
	otherSeal = strings.Repeat("another-seal-", 4)
	at        = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
)

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func pemOf(k *rsa.PrivateKey) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}

func openStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir, testSeal)
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

// leaks says whether text holds the key in any form a reader could use.
func leaks(text string, k *rsa.PrivateKey) bool {
	p8, _ := x509.MarshalPKCS8PrivateKey(k)
	for _, s := range []string{
		"PRIVATE KEY",
		base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PrivateKey(k))[:40],
		base64.StdEncoding.EncodeToString(p8)[:40],
		base64.StdEncoding.EncodeToString([]byte(pemOf(k)))[:40],
	} {
		if strings.Contains(text, s) {
			return true
		}
	}
	return false
}

func TestOpen_NeedsASealLongEnoughAndAFolder(t *testing.T) {
	dir := t.TempDir()
	if _, err := Open(dir, ""); !errors.Is(err, ErrNoSeal) {
		t.Fatalf("no seal: %v", err)
	}
	if _, err := Open(dir, "short-seal"); err == nil || errors.Is(err, ErrNoSeal) {
		t.Fatalf("a short seal: %v", err)
	}
	if _, err := Open(filepath.Join(dir, "missing"), testSeal); err == nil {
		t.Fatal("a folder that isn't there")
	}
	if _, err := Open(dir, testSeal); err != nil {
		t.Fatal(err)
	}
}

func TestSeal_OpensOnlyWithTheSameSealForTheSameApp(t *testing.T) {
	s, dir := openStore(t)
	key := newKey(t)
	box, err := s.Seal("7", key, at, "op@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if box.Fingerprint != github.Fingerprint(key) || box.SetBy != "op@example.com" || box.SetAt != "2026-12-27T10:00:00Z" {
		t.Fatalf("box = %+v", box)
	}
	got, err := s.Unseal("7", box)
	if err != nil || !got.Equal(key) {
		t.Fatalf("unseal: %v", err)
	}
	if _, err := s.Unseal("8", box); err == nil {
		t.Fatal("App 8 opened App 7's key")
	}
	other, err := Open(dir, otherSeal)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Unseal("7", box); err == nil {
		t.Fatal("another seal opened the key")
	}
	raw, _ := base64.StdEncoding.DecodeString(box.Box)
	raw[len(raw)-1] ^= 1
	tampered := *box
	tampered.Box = base64.StdEncoding.EncodeToString(raw)
	if _, err := s.Unseal("7", &tampered); err == nil {
		t.Fatal("a changed box opened")
	}
	wrong := *box
	wrong.Fingerprint = github.Fingerprint(newKey(t))
	if _, err := s.Unseal("7", &wrong); err == nil {
		t.Fatal("a box opened under another key's fingerprint")
	}
	if leaks(box.Box, key) {
		t.Fatal("the box holds the key in the clear")
	}
}

func TestSave_KeepsTheKeySealedInAFileOnlyTheServiceReads(t *testing.T) {
	s, dir := openStore(t)
	key, prev := newKey(t), newKey(t)
	box, _ := s.Seal("7", key, at, "op")
	old, _ := s.Seal("7", prev, at.Add(-time.Hour), "op")
	if err := s.Save(&Record{AppID: "7", Key: box, Previous: old}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, RecordFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if leaks(string(raw), key) || leaks(string(raw), prev) {
		t.Fatalf("maker.json holds a key in the clear:\n%s", raw)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", st.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("left behind: %v", entries)
	}
	rec, err := s.Load()
	if err != nil || rec == nil {
		t.Fatalf("load: %v %v", rec, err)
	}
	if rec.Version != 1 || rec.AppID != "7" || rec.Key.Fingerprint != box.Fingerprint || rec.Previous.Fingerprint != old.Fingerprint {
		t.Fatalf("rec = %+v", rec)
	}
	if got, err := s.Unseal("7", rec.Key); err != nil || !got.Equal(key) {
		t.Fatalf("the saved key: %v", err)
	}
}

func TestLoad_NoFileIsNoRecordAndABrokenOneIsAnError(t *testing.T) {
	s, dir := openStore(t)
	if rec, err := s.Load(); rec != nil || err != nil {
		t.Fatalf("no file: %v %v", rec, err)
	}
	if err := os.WriteFile(filepath.Join(dir, RecordFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(); err == nil {
		t.Fatal("a broken maker.json loaded")
	}
}

func TestRemove_DeletesTheRecordAndIsQuietWhenThereIsNone(t *testing.T) {
	s, dir := openStore(t)
	box, _ := s.Seal("7", newKey(t), at, "op")
	if err := s.Save(&Record{AppID: "7", Key: box}); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, RecordFile)); !os.IsNotExist(err) {
		t.Fatalf("maker.json is still there: %v", err)
	}
	if err := s.Remove(); err != nil {
		t.Fatalf("again: %v", err)
	}
}

func TestStranded_SaysAKeyIsStoredWhateverTheSeal(t *testing.T) {
	s, dir := openStore(t)
	if Stranded(dir) {
		t.Fatal("nothing stored")
	}
	box, _ := s.Seal("7", newKey(t), at, "op")
	if err := s.Save(&Record{AppID: "7", Key: box}); err != nil {
		t.Fatal(err)
	}
	if !Stranded(dir) {
		t.Fatal("a stored key not seen")
	}
}

func TestAudit_AppendsALineEachAndReadsNewestFirst(t *testing.T) {
	s, dir := openStore(t)
	if h, err := s.History(10); err != nil || len(h) != 0 {
		t.Fatalf("no file: %v %v", h, err)
	}
	for i := 0; i < 12; i++ {
		if err := s.Append(Entry{At: fmt.Sprintf("2026-12-27T10:%02d:00Z", i), Action: "replace", By: "op", App: "7", OK: true}); err != nil {
			t.Fatal(err)
		}
	}
	h, err := s.History(10)
	if err != nil || len(h) != 10 || h[0].At != "2026-12-27T10:11:00Z" || h[9].At != "2026-12-27T10:02:00Z" {
		t.Fatalf("history = %v %v", h, err)
	}
	path := filepath.Join(dir, AuditFile)
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", st.Mode().Perm())
	}
	f, _ := os.Open(path)
	defer f.Close()
	lines := 0
	for sc := bufio.NewScanner(f); sc.Scan(); lines++ {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("line %d: %v", lines+1, err)
		}
	}
	if lines != 12 {
		t.Fatalf("%d lines, want 12", lines)
	}
}
