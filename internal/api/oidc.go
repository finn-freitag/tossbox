package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/finn-freitag/tossbox/internal/core"
	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/secrets"
	"github.com/finn-freitag/tossbox/internal/store"
)

// Single sign-on: OpenID Connect authorization code flow with PKCE (S256),
// state and nonce. The state, nonce, PKCE verifier and the page to return to
// travel in a short-lived cookie that is encrypted and authenticated with the
// dashboard's secret key (no server-side state). Provider metadata is
// discovered from the issuer URL on first use and cached.

const (
	oidcCookie     = "tossbox_oidc"
	oidcCookiePath = "/api/auth/oidc"
	oidcFlowTTL    = 10 * time.Minute
)

type oidcFlow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Redirect string `json:"r"`
	Expires  int64  `json:"e"`
}

type oidcClient struct {
	provider *oidc.Provider
	verifier *oidc.IDTokenVerifier
	oauth    *oauth2.Config
}

// oidcState caches the discovered provider (retried after failures).
type oidcState struct {
	mu     sync.Mutex
	client *oidcClient
	// httpClient is used for discovery, token and userinfo requests.
	httpClient *http.Client
}

func (s *Server) oidcClient(ctx context.Context) (*oidcClient, error) {
	s.oidc.mu.Lock()
	defer s.oidc.mu.Unlock()
	if s.oidc.client != nil {
		return s.oidc.client, nil
	}
	cfg := s.core.Config().OIDC
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// The provider keeps the HTTP client of this context (not its deadline)
	// for later key set refreshes.
	p, err := oidc.NewProvider(oidc.ClientContext(dctx, s.oidc.httpClient), cfg.Issuer)
	if err != nil {
		return nil, err
	}
	c := &oidcClient{
		provider: p,
		verifier: p.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		oauth: &oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, Endpoint: p.Endpoint(),
			RedirectURL: cfg.RedirectURL, Scopes: cfg.Scopes,
		},
	}
	s.oidc.client = c
	return c, nil
}

// safeRedirect only allows local paths. Browsers strip tabs and newlines
// and treat backslashes like slashes when resolving a Location header, so
// anything containing control characters or backslashes is refused, and
// the value must parse as a plain path (no scheme, no host).
func safeRedirect(p string) string {
	if p == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "/api/") ||
		strings.ContainsRune(p, '\\') {
		return "/"
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return "/"
		}
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || !strings.HasPrefix(u.Path, "/") ||
		strings.HasPrefix(u.Path, "//") {
		return "/"
	}
	if dec, err := url.PathUnescape(u.Path); err != nil || strings.HasPrefix(dec, "//") {
		return "/"
	}
	return p
}

// oidcFail sends the browser back to the login page with a message.
func (s *Server) oidcFail(w http.ResponseWriter, r *http.Request, msg string) {
	http.Redirect(w, r, "/login?sso_error="+url.QueryEscape(msg), http.StatusFound)
}

func (s *Server) secureCookie(r *http.Request) bool {
	return s.core.Config().SecureCookies || r.TLS != nil
}

func (s *Server) oidcLogin(w http.ResponseWriter, r *http.Request) {
	if !s.core.Config().OIDC.Enabled() {
		writeError(w, model.Errf(model.CodeNotFound, "single sign-on is not configured"))
		return
	}
	c, err := s.oidcClient(r.Context())
	if err != nil {
		s.log.Error("single sign-on discovery failed", "err", err)
		s.oidcFail(w, r, "The identity provider is not reachable. Try again later.")
		return
	}
	state, err1 := secrets.Token("")
	nonce, err2 := secrets.Token("")
	if err1 != nil || err2 != nil {
		s.oidcFail(w, r, "Single sign-on failed.")
		return
	}
	f := oidcFlow{State: state, Nonce: nonce, Verifier: oauth2.GenerateVerifier(),
		Redirect: safeRedirect(r.URL.Query().Get("redirect")), Expires: time.Now().Add(oidcFlowTTL).Unix()}
	raw, _ := json.Marshal(f)
	sealed, err := s.core.Seal(string(raw))
	if err != nil {
		s.oidcFail(w, r, "Single sign-on failed.")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: sealed, Path: oidcCookiePath, MaxAge: int(oidcFlowTTL.Seconds()),
		HttpOnly: true, Secure: s.secureCookie(r), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, c.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(f.Verifier)), http.StatusFound)
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	cfg := s.core.Config().OIDC
	if !cfg.Enabled() {
		writeError(w, model.Errf(model.CodeNotFound, "single sign-on is not configured"))
		return
	}
	ck, err := r.Cookie(oidcCookie)
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: "", Path: oidcCookiePath, MaxAge: -1, HttpOnly: true,
		Secure: s.secureCookie(r), SameSite: http.SameSiteLaxMode})
	if err != nil {
		s.oidcFail(w, r, "The sign-on session expired. Please try again.")
		return
	}
	var f oidcFlow
	plain, err := s.core.Unseal(ck.Value)
	if err != nil || json.Unmarshal([]byte(plain), &f) != nil || time.Now().Unix() > f.Expires {
		s.oidcFail(w, r, "The sign-on session expired. Please try again.")
		return
	}
	q := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1 {
		s.oidcFail(w, r, "Invalid sign-on response (state mismatch). Please try again.")
		return
	}
	if e := q.Get("error"); e != "" {
		msg := "The identity provider refused the sign-on"
		if d := q.Get("error_description"); d != "" && len(d) < 200 {
			msg += ": " + d
		}
		s.oidcFail(w, r, msg+".")
		return
	}
	c, err := s.oidcClient(r.Context())
	if err != nil {
		s.log.Error("single sign-on discovery failed", "err", err)
		s.oidcFail(w, r, "The identity provider is not reachable. Try again later.")
		return
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(r.Context(), s.oidc.httpClient), 20*time.Second)
	defer cancel()
	tok, err := c.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(f.Verifier))
	if err != nil {
		s.log.Warn("single sign-on code exchange failed", "err", oauthErr(err))
		s.oidcFail(w, r, "Single sign-on failed (code exchange).")
		return
	}
	rawID, _ := tok.Extra("id_token").(string)
	if rawID == "" {
		s.oidcFail(w, r, "Single sign-on failed (no ID token).")
		return
	}
	idt, err := c.verifier.Verify(ctx, rawID)
	if err != nil {
		s.log.Warn("single sign-on ID token rejected", "err", err)
		s.oidcFail(w, r, "Single sign-on failed (invalid ID token).")
		return
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(f.Nonce)) != 1 {
		s.oidcFail(w, r, "Single sign-on failed (nonce mismatch).")
		return
	}
	claims := map[string]any{}
	if err := idt.Claims(&claims); err != nil {
		s.oidcFail(w, r, "Single sign-on failed (claims).")
		return
	}
	// Some providers (e.g. Authelia) put email, groups etc. only into the
	// userinfo response: fill in what the ID token lacks.
	if ui, err := c.provider.UserInfo(ctx, oauth2.StaticTokenSource(tok)); err == nil && ui.Subject == idt.Subject {
		extra := map[string]any{}
		if ui.Claims(&extra) == nil {
			for k, v := range extra {
				if _, ok := claims[k]; !ok {
					claims[k] = v
				}
			}
		}
	}
	id := core.OIDCIdentity{
		Issuer: idt.Issuer, Subject: idt.Subject,
		Email: claimString(claims["email"]), EmailVerified: claimBool(claims["email_verified"]),
		Username: claimString(claims[cfg.UsernameClaim]), Groups: claimStrings(claims[cfg.GroupsClaim]),
	}
	u, err := s.core.LoginOIDC(r.Context(), id)
	if err != nil {
		e := model.AsError(err)
		if e.Code == model.CodeInternal {
			s.log.Error("single sign-on login failed", "err", err)
			s.oidcFail(w, r, "Single sign-on failed.")
			return
		}
		s.oidcFail(w, r, e.Msg)
		return
	}
	if err := s.startSession(w, r, u, "sso"); err != nil {
		s.log.Error("create session", "err", err)
		s.oidcFail(w, r, "Single sign-on failed.")
		return
	}
	http.Redirect(w, r, f.Redirect, http.StatusFound)
}

// startSession logs a user in (session cookie + audit entry).
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, u *store.User, method string) error {
	tok, err := secrets.Token("")
	if err != nil {
		return err
	}
	cfg := s.core.Config()
	exp := time.Now().Add(cfg.SessionTTL)
	if err := s.core.Store().CreateSession(r.Context(), secrets.Hash(tok), u.ID, exp); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: tok, Path: "/", Expires: exp, HttpOnly: true,
		Secure: s.secureCookie(r), SameSite: http.SameSiteLaxMode,
	})
	s.core.Store().Audit(r.Context(), u.ID, "auth.login", "", map[string]any{"ip": s.clientIP(r), "method": method})
	return nil
}

// oauthErr strips response bodies from token endpoint errors.
func oauthErr(err error) string {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		if re.ErrorCode != "" {
			return fmt.Sprintf("token endpoint: %s", re.ErrorCode)
		}
		if re.Response != nil {
			return fmt.Sprintf("token endpoint: HTTP %d", re.Response.StatusCode)
		}
	}
	return err.Error()
}

func claimString(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func claimBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "true"
	}
	return false
}

func claimStrings(v any) []string {
	switch x := v.(type) {
	case string:
		if x == "" {
			return nil
		}
		return []string{x}
	case []any:
		var out []string
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
