package forge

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
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A GitHub App acts on a repository through an installation token, which
// it obtains by signing a short JSON Web Token with its private key and
// exchanging it at the installation's access_tokens endpoint (GitHub's
// "Generating a JSON Web Token (JWT) for a GitHub App" and "Generating an
// installation access token for a GitHub App"). The JWT is RS256, issued
// by the app ID, backdated 60 s against clock drift and valid for at most
// ten minutes; this one is valid for nine.

// MinAppKeyBits is the smallest RSA key an app identity is accepted with.
const MinAppKeyBits = 2048

// ErrAppKey is a key that is not an RSA private key of MinAppKeyBits or
// more, in PEM.
var ErrAppKey = errors.New("the key is not an RSA private key")

// ParseAppKey reads a GitHub App's private key: one PEM block, PKCS #1 (as
// GitHub hands it out) or PKCS #8, RSA, of MinAppKeyBits bits or more.
func ParseAppKey(b []byte) (*rsa.PrivateKey, error) {
	block, rest := pem.Decode(b)
	if block == nil || strings.TrimSpace(string(rest)) != "" {
		return nil, ErrAppKey
	}
	var key *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		k, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, ErrAppKey
		}
		key = k
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, ErrAppKey
		}
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, ErrAppKey
		}
		key = rk
	default:
		return nil, ErrAppKey
	}
	if key.N.BitLen() < MinAppKeyBits {
		return nil, ErrAppKey
	}
	return key, nil
}

// AppJWT is the JWT an app with appID signs with key at now, to ask for an
// installation token.
func AppJWT(appID int64, key *rsa.PrivateKey, now time.Time) (string, error) {
	if appID <= 0 || key == nil {
		return "", errors.New("an app JWT needs a positive app ID and a key")
	}
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(struct {
		IssuedAt  int64  `json:"iat"`
		ExpiresAt int64  `json:"exp"`
		Issuer    string `json:"iss"`
	}{now.Add(-60 * time.Second).Unix(), now.Add(9 * time.Minute).Unix(), strconv.FormatInt(appID, 10)})
	if err != nil {
		return "", err
	}
	signing := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// maxInstallationToken bounds the token an exchange may answer with.
const maxInstallationToken = 1024

// InstallationToken exchanges jwt for an installation token of
// installationID on host, a GitHub host. The answer is the token alone:
// its expiry and permissions are the forge's to enforce. A refusal is
// ErrRejected (401), ErrNotFound (404), ErrForbidden (403) or a
// StatusError, as for any request, and an answer without a usable token is
// an error that quotes none of it.
func (c *Client) InstallationToken(ctx context.Context, host, jwt string, installationID int64) (string, error) {
	if installationID <= 0 {
		return "", errors.New("an installation token needs a positive installation ID")
	}
	var raw json.RawMessage
	path := "/app/installations/" + strconv.FormatInt(installationID, 10) + "/access_tokens"
	if err := c.do(ctx, http.MethodPost, host, GitHub, jwt, path, nil, &raw); err != nil {
		if errors.Is(err, ErrNotJSON) {
			// A success answer that is empty or not JSON carries no token.
			return "", ErrNoToken
		}
		return "", err
	}
	// A token of another type than a string is no usable token, as an
	// empty one is: the answer was a success, so the sentence is the same.
	var out struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(raw, &out) != nil {
		return "", ErrNoToken
	}
	if !usableToken(out.Token) {
		return "", ErrNoToken
	}
	return out.Token, nil
}

// usableToken is a non-empty bearer of printable ASCII without a space,
// within maxInstallationToken bytes.
func usableToken(t string) bool {
	if t == "" || len(t) > maxInstallationToken {
		return false
	}
	for i := 0; i < len(t); i++ {
		if t[i] <= ' ' || t[i] > '~' {
			return false
		}
	}
	return true
}

// ErrNoToken is an exchange the forge answered without a usable token.
var ErrNoToken = errors.New("the forge's answer carried no usable token")

// AppLogin is the account name under which the forge shows what the App
// did, a merge included: its slug with "[bot]", from GET /app read with
// the App's own jwt. Every App may read it; it needs no permission of an
// installation. An answer without a usable slug is an error.
func (c *Client) AppLogin(ctx context.Context, host, jwt string) (string, error) {
	var out struct {
		Slug string `json:"slug"`
	}
	if err := c.do(ctx, http.MethodGet, host, GitHub, jwt, "/app", nil, &out); err != nil {
		return "", err
	}
	if !appSlug.MatchString(out.Slug) {
		return "", errors.New("the forge's answer names no usable slug of the hub's app")
	}
	return out.Slug + "[bot]", nil
}

// appSlug is the form of a GitHub App's slug.
var appSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)
