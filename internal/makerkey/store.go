// Package makerkey keeps the maker App's private key when it is set
// from the dashboard (README, "The maker key from the dashboard"), and
// the maker App itself when it is made there (app.go).
//
// The key is sealed on the service's own data folder, which the sandbox
// never mounts: AES-256-GCM under a key derived from
// CODER_MAKER_KEY_SEAL (the deploy generates it into the secrets store),
// bound to the App, so a copy of the folder alone, a backup say, gives
// nothing away. That copy wins over the deploy's key
// (CODER_MAKER_APP_KEY) and takes effect at once; the deploy's stays,
// to go back to. Every change, and every key GitHub refused, is a line
// in maker-audit.jsonl and in the log: when, who, what, fingerprints,
// never a key.
package makerkey

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-coder/internal/github"
)

// The files on the data folder.
const (
	RecordFile = "maker.json"
	AuditFile  = "maker-audit.jsonl"
)

const (
	minSeal = 32 // characters; the deploy generates 48
	info    = "scheff-coder maker key v1"
	// tail is as much of the audit file as History reads.
	tail = 64 << 10
)

// ErrNoSeal is a deploy without CODER_MAKER_KEY_SEAL: no key can be
// kept, so key changes are off.
var ErrNoSeal = errors.New("CODER_MAKER_KEY_SEAL is not set")

// Store is the data folder's maker.json and maker-audit.jsonl.
type Store struct {
	dir  string
	aead cipher.AEAD
}

// Open readies the store in dir, sealing with seal.
func Open(dir, seal string) (*Store, error) {
	if seal == "" {
		return nil, ErrNoSeal
	}
	if len(seal) < minSeal {
		return nil, fmt.Errorf("CODER_MAKER_KEY_SEAL is too short to seal with (%d characters, at least %d)", len(seal), minSeal)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("no data folder at %s to keep a key in", dir)
	}
	key, err := hkdf.Key(sha256.New, []byte(seal), nil, info, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Store{dir: dir, aead: aead}, nil
}

// Record is maker.json: the App the key is for, the key in use, and the
// one it replaced, kept until GitHub refuses it so the dashboard can
// confirm a revocation. App is there when the App itself was made from
// the dashboard: then it is the maker App in use, not the deploy's. A
// service that predates it reads the record as a key for another App
// and sets it aside.
type Record struct {
	Version  int        `json:"version"`
	AppID    string     `json:"app_id"`
	Key      *Sealed    `json:"key,omitempty"`
	Previous *Sealed    `json:"previous,omitempty"`
	App      *AppRecord `json:"app,omitempty"`
}

// AppRecord is a maker App made from the dashboard: its name on GitHub,
// the organisation it is on, its installation once the service found
// it, and when and by whom it was made.
type AppRecord struct {
	Slug         string `json:"slug"`
	Name         string `json:"name"`
	Owner        string `json:"owner"`
	Installation string `json:"installation_id,omitempty"`
	CreatedAt    string `json:"created_at"`
	CreatedBy    string `json:"created_by"`
}

// Sealed is a key as maker.json keeps it: its fingerprint, when and by
// whom it was set, and the key itself sealed (base64 of the nonce and
// the AES-GCM ciphertext of its PKCS#8 DER), bound to the App id and to
// the fingerprint.
type Sealed struct {
	Fingerprint string `json:"fingerprint"`
	SetAt       string `json:"set_at"`
	SetBy       string `json:"set_by"`
	Box         string `json:"sealed"`
}

func additional(appID, fingerprint string) []byte {
	return []byte(info + "\x00app=" + appID + "\x00" + fingerprint)
}

// Seal seals key for App appID.
func (s *Store) Seal(appID string, key *rsa.PrivateKey, at time.Time, by string) (*Sealed, error) {
	if key == nil {
		return nil, errors.New("no key to seal")
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	defer clear(der)
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	fp := github.Fingerprint(key)
	box := s.aead.Seal(nonce, nonce, der, additional(appID, fp))
	return &Sealed{Fingerprint: fp, SetAt: at.UTC().Format(time.RFC3339), SetBy: by, Box: base64.StdEncoding.EncodeToString(box)}, nil
}

// Unseal opens a key sealed for App appID. Another seal, another App, a
// changed box or a fingerprint that isn't the key's: it doesn't open.
func (s *Store) Unseal(appID string, b *Sealed) (*rsa.PrivateKey, error) {
	if b == nil {
		return nil, errors.New("no sealed key")
	}
	raw, err := base64.StdEncoding.DecodeString(b.Box)
	n := s.aead.NonceSize()
	if err != nil || len(raw) <= n {
		return nil, errors.New("the sealed key is damaged")
	}
	der, err := s.aead.Open(nil, raw[:n], raw[n:], additional(appID, b.Fingerprint))
	if err != nil {
		return nil, errors.New("the sealed key doesn't open with this seal for this App")
	}
	defer clear(der)
	k, err := x509.ParsePKCS8PrivateKey(der)
	key, ok := k.(*rsa.PrivateKey)
	if err != nil || !ok {
		return nil, errors.New("the sealed key isn't an RSA key")
	}
	if github.Fingerprint(key) != b.Fingerprint {
		return nil, errors.New("the sealed key isn't the one its fingerprint names")
	}
	return key, nil
}

// Load reads maker.json; nil when there is none.
func (s *Store) Load() (*Record, error) {
	raw, err := os.ReadFile(filepath.Join(s.dir, RecordFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("%s doesn't read: %v", RecordFile, err)
	}
	if r.Version != 1 {
		return nil, fmt.Errorf("%s is version %d; this service reads version 1", RecordFile, r.Version)
	}
	return &r, nil
}

// Save replaces maker.json with r, readable by the service alone.
func (s *Store) Save(r *Record) error {
	r.Version = 1
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(s.dir, RecordFile), append(raw, '\n'))
}

// Remove deletes maker.json; none is no error.
func (s *Store) Remove() error {
	err := os.Remove(filepath.Join(s.dir, RecordFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Stranded says a key set from the dashboard is stored in dir, whether
// or not there is a seal to open it with.
func Stranded(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, RecordFile))
	return err == nil
}

// replaceFile writes path whole or not at all: a file beside it, synced,
// then renamed over it.
func replaceFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // gone once renamed
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Entry is a line of the audit: a change of key or of App, or a key or
// an App refused. Never a key: fingerprints name them.
type Entry struct {
	At string `json:"at"`
	// replace | remove | refused | previous-revoked, and for an App made
	// from the dashboard app-created | app-refused | installed
	Action      string `json:"action"`
	By          string `json:"by,omitempty"`
	App         string `json:"app"`
	Slug        string `json:"slug,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Previous    string `json:"previous,omitempty"`
	OK          bool   `json:"ok"`
	Reason      string `json:"reason,omitempty"`
}

// Append adds e to the audit file.
func (s *Store) Append(e Entry) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, AuditFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// History is the audit's last n lines, newest first.
func (s *Store) History(n int) ([]Entry, error) {
	out := []Entry{}
	f, err := os.Open(filepath.Join(s.dir, AuditFile))
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	from := max(st.Size()-tail, 0)
	raw, err := io.ReadAll(io.NewSectionReader(f, from, st.Size()-from))
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if from > 0 && len(lines) > 0 {
		lines = lines[1:] // the first line read is cut
	}
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		var e Entry
		if json.Unmarshal([]byte(lines[i]), &e) == nil {
			out = append(out, e)
		}
	}
	return out, nil
}
