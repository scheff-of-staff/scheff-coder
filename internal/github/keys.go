package github

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net/http"
)

// Fingerprint names a key without giving it away: the fingerprint GitHub
// lists under an App's private keys, SHA-256 of the public key's DER
// (SubjectPublicKeyInfo) in base64, as `openssl rsa -in KEY.pem -pubout
// -outform DER | openssl sha256 -binary | openssl base64` prints it. The
// dashboard shows it and the audit records it, so the operator can tell
// which key on the App's page is the one in use. "" for no key.
func Fingerprint(k *rsa.PrivateKey) string {
	if k == nil {
		return ""
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(der)
	return "SHA256:" + base64.StdEncoding.EncodeToString(sum[:])
}

// IdentityWith is Identity asked with a JWT signed by key instead of the
// App's own: GitHub answers only if key is one of this App's keys, so a
// pasted key is proven before it is kept. The App's key is untouched.
func (a *App) IdentityWith(ctx context.Context, key *rsa.PrivateKey) (AppInfo, error) {
	jwt, err := a.jwtWith(key)
	if err != nil {
		return AppInfo{}, err
	}
	var out AppInfo
	if err := a.do(ctx, "Bearer "+jwt, http.MethodGet, "/app", nil, &out, []string{jwt}); err != nil {
		return AppInfo{}, err
	}
	return out, nil
}

// Refused reports whether err is GitHub turning the App's JWT away
// (401): the key isn't one of the App's, or was deleted on its page.
func Refused(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.code == http.StatusUnauthorized
}
