package http

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/wit/wit-backend/internal/domain"
	"github.com/wit/wit-backend/internal/usecase"
)

type fakeSSO struct {
	calls int
	user  *domain.User
	err   error
}

func (f *fakeSSO) SignIn(context.Context, usecase.SSOIdentity) (*domain.User, error) {
	f.calls++
	return f.user, f.err
}
func (f *fakeSSO) GetByID(context.Context, uuid.UUID) (*domain.User, error) { return f.user, nil }

// fakeIdP is just enough of W System: discovery, keys and a token endpoint
// whose id_token each test can spoil.
type fakeIdP struct {
	*httptest.Server
	nonce, aud string
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIdP{aud: "client-1"}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]any{
			"issuer": f.URL, "authorization_endpoint": f.URL + "/oauth/authorize",
			"token_endpoint": f.URL + "/oauth/token", "jwks_uri": f.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		enc := base64.RawURLEncoding.EncodeToString
		writeJSON(w, 200, map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
			"n": enc(key.N.Bytes()), "e": enc(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
			"iss": f.URL, "aud": f.aud, "sub": "emp-1", "nonce": f.nonce,
			"exp": time.Now().Add(time.Minute).Unix(), "iat": time.Now().Unix(),
			"email": "a@wit.id", "email_verified": true, "name": "A",
		})
		tok.Header["kid"] = "k1"
		signed, _ := tok.SignedString(key)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "x", "token_type": "Bearer", "id_token": signed,
		})
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func newSSOTest(t *testing.T) (*fakeIdP, *fakeSSO, *WSystemHandler) {
	idp := newFakeIdP(t)
	sso := &fakeSSO{user: &domain.User{ID: uuid.New(), Role: domain.RoleViewer, Status: domain.StatusActive}}
	h := NewWSystemHandler(
		OIDCConfig{Issuer: idp.URL, ClientID: "client-1", ClientSecret: "s", RedirectURI: "http://localhost/cb"},
		"http://app", "a-test-secret-that-is-long-enough-000", sso, sso,
		NewTokenManager("a-test-secret-that-is-long-enough-000", time.Hour))
	return idp, sso, h
}

// start runs the first leg and returns the state cookie and query it sent.
func start(t *testing.T, h *WSystemHandler) (*http.Cookie, url.Values) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.Start(rec, httptest.NewRequest("GET", "/auth/wsystem", nil))
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || rec.Code != http.StatusFound || len(rec.Result().Cookies()) != 1 {
		t.Fatalf("start: code %d, location %q", rec.Code, rec.Header().Get("Location"))
	}
	return rec.Result().Cookies()[0], loc.Query()
}

func callback(h *WSystemHandler, c *http.Cookie, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/auth/wsystem/callback?"+query, nil)
	if c != nil {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.Callback(rec, req)
	return rec
}

func handoff(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == ssoHandoffCookie && c.Value != "" {
			return c
		}
	}
	return nil
}

func TestWSystemCallback(t *testing.T) {
	cases := []struct {
		name       string
		spoil      func(*fakeIdP, url.Values) string // returns the callback query
		signInErr  error
		wantTarget string
		wantSignIn bool
		noCookie   bool
	}{
		{name: "success", wantTarget: "http://app/?sso=done", wantSignIn: true},
		{name: "wrong state", spoil: func(*fakeIdP, url.Values) string { return "code=c&state=nope" },
			wantTarget: "http://app/?sso_error=expired"},
		{name: "no state cookie", noCookie: true, wantTarget: "http://app/?sso_error=expired"},
		{name: "wrong audience", spoil: func(f *fakeIdP, q url.Values) string {
			f.aud = "someone-else"
			return "code=c&state=" + q.Get("state")
		}, wantTarget: "http://app/?sso_error=failed"},
		{name: "wrong nonce", spoil: func(f *fakeIdP, q url.Values) string {
			f.nonce = "replayed"
			return "code=c&state=" + q.Get("state")
		}, wantTarget: "http://app/?sso_error=failed"},
		{name: "access denied by W System", spoil: func(_ *fakeIdP, q url.Values) string {
			return "error=access_denied&state=" + q.Get("state")
		}, wantTarget: "http://app/?sso_error=access_denied"},
		{name: "suspended here", signInErr: domain.ErrForbidden,
			wantTarget: "http://app/?sso_error=access_denied", wantSignIn: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			idp, sso, h := newSSOTest(t)
			sso.err = tc.signInErr
			c, q := start(t, h)
			if q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" {
				t.Fatalf("authorize query missing PKCE or nonce: %v", q)
			}
			idp.nonce = q.Get("nonce")
			query := "code=c&state=" + q.Get("state")
			if tc.spoil != nil {
				query = tc.spoil(idp, q)
			}
			if tc.noCookie {
				c = nil
			}
			rec := callback(h, c, query)
			if got := rec.Header().Get("Location"); got != tc.wantTarget {
				t.Errorf("redirect = %q, want %q", got, tc.wantTarget)
			}
			if (sso.calls > 0) != tc.wantSignIn {
				t.Errorf("sign-in calls = %d", sso.calls)
			}
			if got, want := handoff(rec) != nil, tc.name == "success"; got != want {
				t.Errorf("session handoff issued = %v, want %v", got, want)
			}
		})
	}
}

func TestWSystemSession(t *testing.T) {
	idp, _, h := newSSOTest(t)
	c, q := start(t, h)
	idp.nonce = q.Get("nonce")
	cookie := handoff(callback(h, c, "code=c&state="+q.Get("state")))

	session := func(ck *http.Cookie) int {
		req := httptest.NewRequest("POST", "/auth/wsystem/session", nil)
		if ck != nil {
			req.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		h.Session(rec, req)
		return rec.Code
	}
	if got := session(cookie); got != http.StatusOK {
		t.Fatalf("with handoff: %d", got)
	}
	if got := session(nil); got != http.StatusUnauthorized {
		t.Fatalf("without cookie: %d", got)
	}
	// The state cookie is signed too, but must not stand in for a handoff.
	forged := &http.Cookie{Name: ssoHandoffCookie, Value: c.Value}
	if got := session(forged); got != http.StatusUnauthorized {
		t.Fatalf("with a state cookie as handoff: %d", got)
	}
}
