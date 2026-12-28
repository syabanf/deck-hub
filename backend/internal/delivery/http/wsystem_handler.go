package http

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/wit/wit-backend/internal/domain"
	"github.com/wit/wit-backend/internal/usecase"
)

// Single sign-on against W System (OpenID Connect, authorization code + PKCE).
//
// The API holds no server-side sessions, so the two things that have to survive
// a redirect travel in short-lived signed HttpOnly cookies: the state/nonce/
// verifier between start and callback, and the signed-in account between the
// callback and the app collecting its token. The token itself is never put in a
// URL, where it would land in history and proxy logs.
const (
	ssoStateCookie   = "wit_sso_state"
	ssoHandoffCookie = "wit_sso_handoff"
	ssoStateTTL      = 10 * time.Minute
	ssoHandoffTTL    = time.Minute
)

// OIDCConfig identifies this app to W System.
type OIDCConfig struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURI  string
}

type ssoUsecase interface {
	SignIn(ctx context.Context, id usecase.SSOIdentity) (*domain.User, error)
}

type ssoUsers interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.User, error)
}

// WSystemHandler serves /auth/wsystem. A zero OIDCConfig leaves SSO switched
// off: only the status endpoint answers, saying so.
type WSystemHandler struct {
	cfg        OIDCConfig
	appBaseURL string
	sso        ssoUsecase
	users      ssoUsers
	tokens     *TokenManager
	key        []byte

	mu       sync.Mutex
	provider *oidc.Provider
}

// NewWSystemHandler wires a WSystemHandler. secret signs the SSO cookies.
func NewWSystemHandler(cfg OIDCConfig, appBaseURL, secret string, sso ssoUsecase, users ssoUsers, tokens *TokenManager) *WSystemHandler {
	// A key of its own, so a cookie can never pass as an API token.
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("wsystem-sso-cookie"))
	return &WSystemHandler{
		cfg:        cfg,
		appBaseURL: strings.TrimRight(appBaseURL, "/"),
		sso:        sso,
		users:      users,
		tokens:     tokens,
		key:        mac.Sum(nil),
	}
}

func (h *WSystemHandler) enabled() bool { return h.cfg.Issuer != "" }

type ssoState struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Expires  int64  `json:"e"`
}

type ssoHandoff struct {
	UserID  uuid.UUID `json:"u"`
	Expires int64     `json:"e"`
}

// Status tells the sign-in screen whether to offer W System.
func (h *WSystemHandler) Status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": h.enabled()})
}

// Start is also the Launch URL W System's portal and OS open.
func (h *WSystemHandler) Start(w http.ResponseWriter, r *http.Request) {
	if !h.enabled() {
		http.NotFound(w, r)
		return
	}
	oauth, _, err := h.client()
	if err != nil {
		log.Printf("sso: discovery: %v", err)
		h.fail(w, r, "unavailable")
		return
	}
	st := ssoState{
		State:    oauth2.GenerateVerifier(),
		Nonce:    oauth2.GenerateVerifier(),
		Verifier: oauth2.GenerateVerifier(),
		Expires:  time.Now().Add(ssoStateTTL).Unix(),
	}
	h.setCookie(w, ssoStateCookie, st, ssoStateTTL)
	http.Redirect(w, r, oauth.AuthCodeURL(st.State,
		oidc.Nonce(st.Nonce), oauth2.S256ChallengeOption(st.Verifier)), http.StatusFound)
}

// Callback is the registered redirect URI.
func (h *WSystemHandler) Callback(w http.ResponseWriter, r *http.Request) {
	if !h.enabled() {
		http.NotFound(w, r)
		return
	}
	var st ssoState
	stateOK := h.readCookie(r, ssoStateCookie, &st) && time.Now().Unix() < st.Expires
	h.clearCookie(w, ssoStateCookie)

	q := r.URL.Query()
	if code := q.Get("error"); code != "" {
		reason := "failed"
		if code == "access_denied" {
			reason = "access_denied"
		}
		log.Printf("sso: authorization refused (%s)", reason)
		h.fail(w, r, reason)
		return
	}
	if !stateOK || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(st.State)) != 1 {
		log.Printf("sso: state missing, expired or mismatched")
		h.fail(w, r, "expired")
		return
	}

	identity, err := h.exchange(r.Context(), q.Get("code"), st)
	if err != nil {
		log.Printf("sso: %v", err)
		h.fail(w, r, "failed")
		return
	}
	user, err := h.sso.SignIn(r.Context(), identity)
	if err != nil {
		log.Printf("sso: %v", err)
		if errors.Is(err, domain.ErrForbidden) {
			h.fail(w, r, "access_denied")
			return
		}
		h.fail(w, r, "failed")
		return
	}
	h.setCookie(w, ssoHandoffCookie,
		ssoHandoff{UserID: user.ID, Expires: time.Now().Add(ssoHandoffTTL).Unix()}, ssoHandoffTTL)
	http.Redirect(w, r, h.appBaseURL+"/?sso=done", http.StatusFound)
}

// Session hands the app its token, once, after a successful callback.
func (h *WSystemHandler) Session(w http.ResponseWriter, r *http.Request) {
	var hand ssoHandoff
	ok := h.enabled() && h.readCookie(r, ssoHandoffCookie, &hand) && time.Now().Unix() < hand.Expires
	h.clearCookie(w, ssoHandoffCookie)
	if !ok {
		writeError(w, fmt.Errorf("%w: no sign-in waiting", domain.ErrUnauthorized))
		return
	}
	user, err := h.users.GetByID(r.Context(), hand.UserID)
	if err != nil || user.Status == domain.StatusSuspended {
		writeError(w, fmt.Errorf("%w: this account is not active", domain.ErrUnauthorized))
		return
	}
	token, err := h.tokens.Generate(user)
	if err != nil {
		writeError(w, err)
		return
	}
	noteActor(r.Context(), user.ID.String(), string(user.Role))
	writeJSON(w, http.StatusOK, loginResponse{Token: token, User: toUserResponse(user)})
}

// client discovers W System on first use, so it being down never stops the API
// from booting. A failed discovery is retried on the next sign-in.
func (h *WSystemHandler) client() (*oauth2.Config, *oidc.Provider, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.provider == nil {
		// The provider keeps this context for later key fetches, so it must
		// not be a request's; the client timeout bounds each call instead.
		ctx := oidc.ClientContext(context.Background(), &http.Client{Timeout: 10 * time.Second})
		p, err := oidc.NewProvider(ctx, h.cfg.Issuer)
		if err != nil {
			return nil, nil, err
		}
		h.provider = p
	}
	return &oauth2.Config{
		ClientID:     h.cfg.ClientID,
		ClientSecret: h.cfg.ClientSecret,
		RedirectURL:  h.cfg.RedirectURI,
		Endpoint:     h.provider.Endpoint(),
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
	}, h.provider, nil
}

// exchange redeems the code and verifies the id_token: signature, iss, aud,
// exp (by the library) and nonce (here).
func (h *WSystemHandler) exchange(ctx context.Context, code string, st ssoState) (usecase.SSOIdentity, error) {
	var none usecase.SSOIdentity
	oauth, provider, err := h.client()
	if err != nil {
		return none, fmt.Errorf("discovery: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	tok, err := oauth.Exchange(ctx, code, oauth2.VerifierOption(st.Verifier))
	if err != nil {
		// The library's error quotes the response body; keep only the code.
		var re *oauth2.RetrieveError
		if errors.As(err, &re) {
			return none, fmt.Errorf("token exchange refused: %s", re.ErrorCode)
		}
		return none, errors.New("token exchange failed")
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok {
		return none, errors.New("token response has no id_token")
	}
	idToken, err := provider.Verifier(&oidc.Config{ClientID: h.cfg.ClientID}).Verify(ctx, raw)
	if err != nil {
		return none, fmt.Errorf("id_token rejected: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(st.Nonce)) != 1 {
		return none, errors.New("id_token rejected: nonce mismatch")
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Name          string `json:"name"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return none, fmt.Errorf("read claims: %w", err)
	}
	return usecase.SSOIdentity{
		Subject:       idToken.Subject,
		Email:         claims.Email,
		EmailVerified: claims.EmailVerified,
		Name:          claims.Name,
	}, nil
}

// fail sends the person back to the app, which explains and does not retry.
func (h *WSystemHandler) fail(w http.ResponseWriter, r *http.Request, reason string) {
	http.Redirect(w, r, h.appBaseURL+"/?sso_error="+url.QueryEscape(reason), http.StatusFound)
}

func (h *WSystemHandler) sign(name, payload string) string {
	mac := hmac.New(sha256.New, h.key)
	mac.Write([]byte(name + "." + payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (h *WSystemHandler) cookie(name, value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   strings.HasPrefix(h.cfg.RedirectURI, "https://"),
		SameSite: http.SameSiteLaxMode,
	}
}

func (h *WSystemHandler) setCookie(w http.ResponseWriter, name string, v any, ttl time.Duration) {
	raw, _ := json.Marshal(v) // plain structs of strings and ints cannot fail
	payload := base64.RawURLEncoding.EncodeToString(raw)
	http.SetCookie(w, h.cookie(name, payload+"."+h.sign(name, payload), int(ttl.Seconds())))
}

func (h *WSystemHandler) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, h.cookie(name, "", -1))
}

func (h *WSystemHandler) readCookie(r *http.Request, name string, v any) bool {
	c, err := r.Cookie(name)
	if err != nil {
		return false
	}
	payload, sig, ok := strings.Cut(c.Value, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(h.sign(name, payload))) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	return err == nil && json.Unmarshal(raw, v) == nil
}
