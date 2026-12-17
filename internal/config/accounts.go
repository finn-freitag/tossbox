package config

import (
	"fmt"
	"strconv"
	"strings"
)

// SMTP is the mail server for email notifications (TOSSBOX_SMTP_*).
type SMTP struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	TLS      string // starttls | tls | none
}

// OIDC configures single sign-on (TOSSBOX_OIDC_*).
type OIDC struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	Scopes       []string
	ButtonLabel  string
	// RedirectURL defaults to TOSSBOX_PUBLIC_URL + /api/auth/oidc/callback.
	RedirectURL string
	// UsernameClaim names the claim new usernames are taken from.
	UsernameClaim string
	// GroupsClaim names the claim with the user's groups.
	GroupsClaim string
	// AllowedGroups: if set, only members of one of them may log in.
	AllowedGroups []string
	// AdminGroups: if set, members become admins and everybody else
	// becomes a user on each login (the role follows the identity provider).
	AdminGroups []string
	// AutoCreate creates unknown users on first login.
	AutoCreate bool
	// LinkByEmail links a first login to the local user with the same
	// (verified) email address.
	LinkByEmail bool
}

// Enabled reports whether single sign-on is configured.
func (o OIDC) Enabled() bool { return o.Issuer != "" && o.ClientID != "" }

func boolEnv(k string, def bool) (bool, error) {
	v := strings.ToLower(env(k, strconv.FormatBool(def)))
	switch v {
	case "true", "1", "yes", "on":
		return true, nil
	case "false", "0", "no", "off":
		return false, nil
	}
	return false, fmt.Errorf("%s: want true or false, got %q", k, v)
}

// loadAccounts reads SMTP, OIDC and login settings.
func (c *Config) loadAccounts() error {
	var err error
	c.SMTP = SMTP{
		Host:     env("TOSSBOX_SMTP_HOST", ""),
		Username: env("TOSSBOX_SMTP_USERNAME", ""),
		Password: env("TOSSBOX_SMTP_PASSWORD", ""),
		From:     env("TOSSBOX_SMTP_FROM", ""),
		TLS:      strings.ToLower(env("TOSSBOX_SMTP_TLS", "starttls")),
	}
	if p := env("TOSSBOX_SMTP_PORT", ""); p != "" {
		if c.SMTP.Port, err = strconv.Atoi(p); err != nil || c.SMTP.Port < 1 || c.SMTP.Port > 65535 {
			return fmt.Errorf("TOSSBOX_SMTP_PORT: invalid port %q", p)
		}
	}
	switch c.SMTP.TLS {
	case "starttls", "tls", "none":
	default:
		return fmt.Errorf("TOSSBOX_SMTP_TLS: want starttls, tls or none, got %q", c.SMTP.TLS)
	}
	if c.SMTP.Host != "" && c.SMTP.From == "" {
		return fmt.Errorf("TOSSBOX_SMTP_FROM is required when TOSSBOX_SMTP_HOST is set")
	}

	o := OIDC{
		// The issuer must match the provider's exactly (Authentik's ends with "/").
		Issuer:        env("TOSSBOX_OIDC_ISSUER", ""),
		ClientID:      env("TOSSBOX_OIDC_CLIENT_ID", ""),
		ClientSecret:  env("TOSSBOX_OIDC_CLIENT_SECRET", ""),
		Scopes:        list(strings.ReplaceAll(env("TOSSBOX_OIDC_SCOPES", "openid,profile,email"), " ", ",")),
		ButtonLabel:   env("TOSSBOX_OIDC_BUTTON_LABEL", "Sign in with SSO"),
		RedirectURL:   env("TOSSBOX_OIDC_REDIRECT_URL", ""),
		UsernameClaim: env("TOSSBOX_OIDC_USERNAME_CLAIM", "preferred_username"),
		GroupsClaim:   env("TOSSBOX_OIDC_GROUPS_CLAIM", "groups"),
		AllowedGroups: list(env("TOSSBOX_OIDC_ALLOWED_GROUPS", "")),
		AdminGroups:   list(env("TOSSBOX_OIDC_ADMIN_GROUPS", "")),
	}
	if o.AutoCreate, err = boolEnv("TOSSBOX_OIDC_AUTO_CREATE", true); err != nil {
		return err
	}
	if o.LinkByEmail, err = boolEnv("TOSSBOX_OIDC_LINK_BY_EMAIL", false); err != nil {
		return err
	}
	hasOpenID := false
	for _, s := range o.Scopes {
		hasOpenID = hasOpenID || s == "openid"
	}
	if !hasOpenID {
		o.Scopes = append([]string{"openid"}, o.Scopes...)
	}
	if o.Enabled() {
		if !strings.HasPrefix(o.Issuer, "https://") && !strings.HasPrefix(o.Issuer, "http://") {
			return fmt.Errorf("TOSSBOX_OIDC_ISSUER must be an http(s) URL")
		}
		if o.RedirectURL == "" {
			if c.PublicURL == "" {
				return fmt.Errorf("single sign-on needs TOSSBOX_PUBLIC_URL (or TOSSBOX_OIDC_REDIRECT_URL)")
			}
			o.RedirectURL = c.PublicURL + "/api/auth/oidc/callback"
		}
	}
	c.OIDC = o
	pw, err := boolEnv("TOSSBOX_PASSWORD_LOGIN", true)
	if err != nil {
		return err
	}
	c.DisablePasswordLogin = !pw
	if c.DisablePasswordLogin && !o.Enabled() {
		return fmt.Errorf("TOSSBOX_PASSWORD_LOGIN=false needs single sign-on (TOSSBOX_OIDC_ISSUER, TOSSBOX_OIDC_CLIENT_ID)")
	}
	return nil
}
