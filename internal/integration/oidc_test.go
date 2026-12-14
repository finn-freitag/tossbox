package integration

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/finn-freitag/tossbox/internal/config"
	"github.com/finn-freitag/tossbox/internal/core"
)

// fakeIdP is a minimal OpenID provider: discovery, JWKS, token (with PKCE
// check) and userinfo. The next login's claims are set per test step.
type fakeIdP struct {
	srv    *httptest.Server
	key    *rsa.PrivateKey
	mu     sync.Mutex
	codes  map[string]codeInfo
	claims map[string]any // of the next login
	// userinfo claims (merged by the dashboard when missing in the ID token)
	userinfo  map[string]any
	badNonce  bool
	tokenHits int
}

type codeInfo struct{ nonce, challenge string }

func newFakeIdP(t *testing.T) *fakeIdP {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	p := &fakeIdP{key: key, codes: map[string]codeInfo{}}
	mux := http.NewServeMux()
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	iss := p.srv.URL
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": iss, "authorization_endpoint": iss + "/authorize", "token_endpoint": iss + "/token",
			"jwks_uri": iss + "/jwks", "userinfo_endpoint": iss + "/userinfo",
			"id_token_signing_alg_values_supported": []string{"RS256"}, "response_types_supported": []string{"code"},
			"subject_types_supported": []string{"public"}, "code_challenge_methods_supported": []string{"S256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		p.mu.Lock()
		defer p.mu.Unlock()
		p.tokenHits++
		ci, ok := p.codes[r.PostForm.Get("code")]
		delete(p.codes, r.PostForm.Get("code"))
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		user, _, _ := r.BasicAuth()
		if user == "" {
			user = r.PostForm.Get("client_id")
		}
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != ci.challenge || user != "tossbox" {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		c := map[string]any{"iss": iss, "aud": "tossbox", "iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix(), "nonce": ci.nonce}
		if p.badNonce {
			c["nonce"] = "other"
		}
		for k, v := range p.claims {
			c[k] = v
		}
		sig, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
		payload, _ := json.Marshal(c)
		jws, _ := sig.Sign(payload)
		idt, _ := jws.CompactSerialize()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 300, "id_token": idt})
	})
	mux.HandleFunc("GET /userinfo", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		u := map[string]any{"sub": p.claims["sub"]}
		for k, v := range p.userinfo {
			u[k] = v
		}
		json.NewEncoder(w).Encode(u)
	})
	return p
}

// login runs the browser side of the flow and returns the final redirect
// target and the client (with the session cookie on success).
func (p *fakeIdP) login(t *testing.T, e *env, claims map[string]any, tamperState bool) (string, *user) {
	t.Helper()
	p.mu.Lock()
	p.claims = claims
	p.mu.Unlock()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(e.api.URL + "/api/auth/oidc/login?redirect=/devices/new")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	auth, err := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != 302 || err != nil || !strings.HasPrefix(auth.String(), p.srv.URL+"/authorize") {
		t.Fatalf("login redirect: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	q := auth.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" || q.Get("state") == "" || q.Get("client_id") != "tossbox" ||
		!strings.Contains(q.Get("scope"), "openid") {
		t.Fatalf("authorize request: %v", q)
	}
	code := "code-" + q.Get("state")[:8]
	p.mu.Lock()
	p.codes[code] = codeInfo{nonce: q.Get("nonce"), challenge: q.Get("code_challenge")}
	p.mu.Unlock()
	state := q.Get("state")
	if tamperState {
		state = "x" + state
	}
	// The provider redirects back to TOSSBOX_OIDC_REDIRECT_URL.
	cb, _ := url.Parse(q.Get("redirect_uri"))
	resp, err = c.Get(e.api.URL + cb.Path + "?code=" + url.QueryEscape(code) + "&state=" + url.QueryEscape(state))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 302 {
		t.Fatalf("callback: %d", resp.StatusCode)
	}
	u := &user{e: e, c: &http.Client{Jar: jar}}
	var me struct{ ID, Username string }
	if u.do("GET", "/api/auth/me", nil, &me) == 200 {
		u.id, u.name = me.ID, me.Username
	}
	return resp.Header.Get("Location"), u
}

func TestOIDCLogin(t *testing.T) {
	var idp *fakeIdP
	idp = newFakeIdP(t)
	var cfg *config.Config
	e := setup(t, func(c *config.Config, _ *core.Deps) {
		cfg = c
		c.PublicURL = "https://tb.example.com"
		c.OIDC = config.OIDC{Issuer: idp.srv.URL, ClientID: "tossbox", ClientSecret: "s3cret", Scopes: []string{"openid", "profile", "email", "groups"},
			ButtonLabel: "Sign in with Authentik", RedirectURL: "https://tb.example.com/api/auth/oidc/callback",
			UsernameClaim: "preferred_username", GroupsClaim: "groups", AutoCreate: true, LinkByEmail: true}
	})
	e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil)
	var info struct {
		OIDC struct {
			Enabled     bool
			ButtonLabel string `json:"button_label"`
		}
		PasswordLogin bool `json:"password_login"`
	}
	if e.do("GET", "/api/info", nil, &info); !info.OIDC.Enabled || info.OIDC.ButtonLabel != "Sign in with Authentik" || !info.PasswordLogin {
		t.Fatalf("info: %+v", info)
	}
	if code := e.do("PUT", "/api/settings", map[string]any{"new_user_quota": map[string]any{"max_machines": 3}}, nil); code != 200 {
		t.Fatalf("settings: %d", code)
	}

	// 1. First login creates the user with the new-user quota.
	loc, u1 := idp.login(t, e, map[string]any{"sub": "s1", "preferred_username": "Olivia O", "email": "olivia@example.com", "email_verified": true}, false)
	if loc != "/devices/new" || u1.name != "Olivia-O" {
		t.Fatalf("auto-create: %q %+v", loc, u1)
	}
	var me struct {
		Role        string
		Email       string
		HasPassword bool `json:"has_password"`
		SSO         bool
		Quota       struct {
			MaxMachines int `json:"max_machines"`
		}
	}
	u1.do("GET", "/api/auth/me", nil, &me)
	if me.Role != "user" || me.Email != "olivia@example.com" || me.HasPassword || !me.SSO || me.Quota.MaxMachines != 3 {
		t.Fatalf("new sso user: %+v", me)
	}
	if code := u1.do("POST", "/api/me/password", map[string]string{"current_password": "", "new_password": "whatever123"}, nil); code != 409 {
		t.Fatalf("sso user sets password: %d", code)
	}
	// 2. Same subject: same user.
	if _, again := idp.login(t, e, map[string]any{"sub": "s1", "preferred_username": "renamed"}, false); again.id != u1.id {
		t.Fatalf("second login: %+v vs %+v", again, u1)
	}

	// 3. Linking by verified email to an existing local user.
	carl := e.newUser("carl", nil, map[string]any{"email": "Carl@Example.com"})
	if _, u := idp.login(t, e, map[string]any{"sub": "s2", "preferred_username": "carl.idp", "email": "carl@example.com", "email_verified": true}, false); u.id != carl.id {
		t.Fatalf("link by email: %+v", u)
	}
	// ... never by an unverified one (a new user is created instead).
	dora := e.newUser("dora", nil, map[string]any{"email": "dora@example.com"})
	if _, u := idp.login(t, e, map[string]any{"sub": "s3", "preferred_username": "dora", "email": "dora@example.com", "email_verified": false}, false); u.id == "" || u.id == dora.id || u.name != "dora-2" {
		t.Fatalf("unverified email linked: %+v", u)
	}
	// ... and not to a user who already has another identity of this provider.
	if loc, u := idp.login(t, e, map[string]any{"sub": "s4", "email": "carl@example.com", "email_verified": true}, false); u.id != "" || !strings.HasPrefix(loc, "/login?sso_error=") {
		t.Fatalf("second identity linked: %q %+v", loc, u)
	}

	// 4. Claims only in userinfo (Authelia) are used.
	idp.userinfo = map[string]any{"email": "ui@example.com", "email_verified": true, "preferred_username": "uiuser"}
	if _, u := idp.login(t, e, map[string]any{"sub": "s5"}, false); u.name != "uiuser" {
		t.Fatalf("userinfo claims: %+v", u)
	}
	idp.userinfo = nil

	// 5. Broken responses.
	if loc, u := idp.login(t, e, map[string]any{"sub": "s1"}, true); u.id != "" || !strings.Contains(loc, "state") {
		t.Fatalf("state mismatch accepted: %q", loc)
	}
	idp.badNonce = true
	if loc, u := idp.login(t, e, map[string]any{"sub": "s1"}, false); u.id != "" || !strings.Contains(loc, "nonce") {
		t.Fatalf("nonce mismatch accepted: %q", loc)
	}
	idp.badNonce = false
	resp, _ := http.Get(e.api.URL + "/api/auth/oidc/callback?code=x&state=y") // no flow cookie
	if resp.Request.URL.Path != "/login" && !strings.Contains(resp.Request.URL.RawQuery, "sso_error") {
		t.Fatalf("callback without cookie: %v", resp.Request.URL)
	}
	resp.Body.Close()

	// 6. Groups: allowed groups and admin mapping.
	cfg.OIDC.AllowedGroups, cfg.OIDC.AdminGroups = []string{"tossbox"}, []string{"tossbox-admins"}
	if loc, u := idp.login(t, e, map[string]any{"sub": "s1", "groups": []string{"other"}}, false); u.id != "" || !strings.Contains(loc, "sso_error") {
		t.Fatalf("not in allowed group: %q", loc)
	}
	_, u := idp.login(t, e, map[string]any{"sub": "s1", "groups": []string{"tossbox-admins"}}, false)
	if u.do("GET", "/api/auth/me", nil, &me); u.id != u1.id || me.Role != "admin" {
		t.Fatalf("admin group: %+v", me)
	}
	_, u = idp.login(t, e, map[string]any{"sub": "s1", "groups": []string{"tossbox"}}, false)
	if u.do("GET", "/api/auth/me", nil, &me); me.Role != "user" {
		t.Fatalf("admin role not revoked: %+v", me)
	}
	cfg.OIDC.AllowedGroups, cfg.OIDC.AdminGroups = nil, nil

	// 7. No auto-create: unknown users are refused.
	cfg.OIDC.AutoCreate = false
	if loc, u := idp.login(t, e, map[string]any{"sub": "new-guy", "preferred_username": "newguy"}, false); u.id != "" || !strings.Contains(loc, "sso_error") {
		t.Fatalf("auto-create off: %q", loc)
	}
	cfg.OIDC.AutoCreate = true

	// 8. Password login can be disabled.
	cfg.DisablePasswordLogin = true
	if code := e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil); code != 403 {
		t.Fatalf("password login disabled: %d", code)
	}
}
