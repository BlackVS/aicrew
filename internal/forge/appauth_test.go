package forge

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func pemKey(t *testing.T, bits int, pkcs8 bool) ([]byte, *rsa.PrivateKey) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	if pkcs8 {
		der, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), k
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}), k
}

// A key is accepted as PKCS #1 or PKCS #8 RSA of 2048 bits or more, and
// refused in every other form.
func TestParseAppKey(t *testing.T) {
	pk1, _ := pemKey(t, 2048, false)
	pk8, _ := pemKey(t, 2048, true)
	small, _ := pemKey(t, 1024, false)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecDER, _ := x509.MarshalPKCS8PrivateKey(ec)
	ecPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ecDER})
	for _, ok := range [][]byte{pk1, pk8, append(append([]byte{}, pk1...), "\n\n"...)} {
		if _, err := ParseAppKey(ok); err != nil {
			t.Fatalf("a valid key refused: %v", err)
		}
	}
	for name, bad := range map[string][]byte{
		"empty": nil, "not pem": []byte("ghs_notakey"), "rsa 1024": small, "ec": ecPEM,
		"trailing data": append(append([]byte{}, pk1...), "extra"...),
		"two keys":      append(append([]byte{}, pk1...), pk8...),
		"certificate":   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1, 2}}),
		"broken der":    pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte{1, 2, 3}}),
	} {
		if _, err := ParseAppKey(bad); !errors.Is(err, ErrAppKey) {
			t.Fatalf("%s: %v, want ErrAppKey", name, err)
		}
	}
}

// verifyJWT checks jwt's RS256 signature with pub and returns its claims.
func verifyJWT(t *testing.T, jwt string, pub *rsa.PublicKey) map[string]any {
	t.Helper()
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("a JWT of %d parts", len(parts))
	}
	enc := base64.RawURLEncoding
	h, _ := enc.DecodeString(parts[0])
	if string(h) != `{"alg":"RS256","typ":"JWT"}` {
		t.Fatalf("header %s", h)
	}
	sig, err := enc.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("signature: %v", err)
	}
	c, _ := enc.DecodeString(parts[1])
	var claims map[string]any
	if err := json.Unmarshal(c, &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

// The JWT is signed with the app's key, issued by the app ID, backdated
// 60 s and valid for nine minutes.
func TestAppJWT(t *testing.T) {
	_, key := pemKey(t, 2048, false)
	now := time.Unix(1_800_000_000, 0)
	jwt, err := AppJWT(123456, key, now)
	if err != nil {
		t.Fatal(err)
	}
	c := verifyJWT(t, jwt, &key.PublicKey)
	if c["iss"] != "123456" || c["iat"] != float64(now.Unix()-60) || c["exp"] != float64(now.Unix()+540) {
		t.Fatalf("claims %v", c)
	}
	if _, err := AppJWT(0, key, now); err == nil {
		t.Fatal("app ID 0 signed")
	}
}

// appForge serves the installation-token exchange as answer says, after
// checking the JWT, and counts the exchanges.
func appForge(t *testing.T, pub *rsa.PublicKey, answer func(w http.ResponseWriter, jwt string)) (*Client, string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v3/app/installations/77/access_tokens" {
			http.NotFound(w, r)
			return
		}
		jwt, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		verifyJWT(t, jwt, pub)
		answer(w, jwt)
	}))
	t.Cleanup(srv.Close)
	return &Client{HTTP: srv.Client()}, strings.TrimPrefix(srv.URL, "https://")
}

// The exchange gives the installation token, or an error for every other
// answer: a refusal by its status, and an answer without a usable token as
// ErrNoToken.
func TestInstallationToken(t *testing.T) {
	_, key := pemKey(t, 2048, false)
	jwtFor := func() string { j, _ := AppJWT(9, key, time.Now()); return j }
	cases := []struct {
		name   string
		answer func(w http.ResponseWriter, jwt string)
		want   error
		token  string
	}{
		{"issued", func(w http.ResponseWriter, _ string) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_installation0123456789","expires_at":"2030-01-01T00:00:00Z"}`))
		}, nil, "ghs_installation0123456789"},
		{"401", func(w http.ResponseWriter, _ string) { w.WriteHeader(http.StatusUnauthorized) }, ErrRejected, ""},
		{"404", func(w http.ResponseWriter, _ string) { w.WriteHeader(http.StatusNotFound) }, ErrNotFound, ""},
		{"403", func(w http.ResponseWriter, _ string) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"suspended"}`))
		}, ErrForbidden, ""},
		{"500", func(w http.ResponseWriter, _ string) { w.WriteHeader(http.StatusInternalServerError) }, ErrUnreachable, ""},
		{"no token", func(w http.ResponseWriter, _ string) { w.WriteHeader(http.StatusCreated); _, _ = w.Write([]byte(`{}`)) }, ErrNoToken, ""},
		{"token with a space", func(w http.ResponseWriter, _ string) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_a b"}`))
		}, ErrNoToken, ""},
		{"token too long", func(w http.ResponseWriter, _ string) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"` + strings.Repeat("a", maxInstallationToken+1) + `"}`))
		}, ErrNoToken, ""},
		{"empty", func(w http.ResponseWriter, _ string) { w.WriteHeader(http.StatusCreated) }, ErrNoToken, ""},
		// Cut off while its body was read: no answer, not one without a token.
		{"cut short", func(w http.ResponseWriter, _ string) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_`))
		}, ErrUnreachable, ""},
	}
	for _, c := range cases {
		cl, host := appForge(t, &key.PublicKey, c.answer)
		tok, err := cl.InstallationToken(context.Background(), host, jwtFor(), 77)
		if c.want == nil {
			if err != nil || tok != c.token {
				t.Fatalf("%s: %q, %v", c.name, tok, err)
			}
			continue
		}
		if !errors.Is(err, c.want) || tok != "" {
			t.Fatalf("%s: %q, %v, want %v", c.name, tok, err, c.want)
		}
	}
	if _, err := NewClient().InstallationToken(context.Background(), "github.com", jwtFor(), 0); err == nil {
		t.Fatal("installation 0 asked for")
	}
}

// A redirect to another host is refused: the JWT never leaves the forge's
// host.
func TestInstallationTokenRefusesRedirect(t *testing.T) {
	_, key := pemKey(t, 2048, false)
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the redirect was followed with %q", r.Header.Get("Authorization"))
	}))
	defer other.Close()
	cl, host := appForge(t, &key.PublicKey, func(w http.ResponseWriter, _ string) {
		w.Header().Set("Location", other.URL+"/steal")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	jwt, _ := AppJWT(9, key, time.Now())
	if _, err := cl.InstallationToken(context.Background(), host, jwt, 77); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("redirect: %v", err)
	}
}
