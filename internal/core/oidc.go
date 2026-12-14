package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/store"
)

// OIDCIdentity is a verified single sign-on login (from the ID token and
// userinfo claims).
type OIDCIdentity struct {
	Issuer        string
	Subject       string
	Email         string
	EmailVerified bool
	Username      string // the configured username claim
	Groups        []string
}

func memberOf(groups, want []string) bool {
	for _, g := range groups {
		if slices.Contains(want, g) {
			return true
		}
	}
	return false
}

// LoginOIDC maps a single sign-on identity to a user:
//  1. a user already linked to (issuer, subject);
//  2. else, with TOSSBOX_OIDC_LINK_BY_EMAIL, the one local user with that
//     email address, if the provider says the address is verified (never by
//     an unverified address) and the user isn't linked to another identity
//     of this provider yet;
//  3. else, with TOSSBOX_OIDC_AUTO_CREATE, a new user with the settings'
//     new_user_quota.
//
// TOSSBOX_OIDC_ALLOWED_GROUPS restricts who may log in;
// TOSSBOX_OIDC_ADMIN_GROUPS sets the role on every login.
func (s *Service) LoginOIDC(ctx context.Context, id OIDCIdentity) (*store.User, error) {
	o := s.cfg.OIDC
	if id.Issuer == "" || id.Subject == "" {
		return nil, model.Errf(model.CodeUnauthorized, "the identity provider sent no subject")
	}
	if len(o.AllowedGroups) > 0 && !memberOf(id.Groups, o.AllowedGroups) && !memberOf(id.Groups, o.AdminGroups) {
		return nil, model.Errf(model.CodeForbidden, "your account is not in a group allowed to use TossBox")
	}
	email := ""
	if id.EmailVerified {
		email = strings.TrimSpace(id.Email)
	}

	u, err := s.store.UserByIdentity(ctx, id.Issuer, id.Subject)
	if err == nil {
		return s.syncSSORole(ctx, u, id.Groups)
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	if o.LinkByEmail && email != "" {
		users, err := s.store.UsersByEmail(ctx, email)
		if err != nil {
			return nil, err
		}
		switch len(users) {
		case 0:
		case 1:
			u := users[0]
			linked, err := s.store.UserHasIdentityFrom(ctx, u.ID, id.Issuer)
			if err != nil {
				return nil, err
			}
			if linked {
				return nil, model.Errf(model.CodeConflict, "the account with your email address is linked to another login of this identity provider; ask an admin")
			}
			if err := s.store.LinkIdentity(ctx, id.Issuer, id.Subject, u.ID, email); err != nil {
				return nil, err
			}
			s.store.Audit(ctx, u.ID, "auth.sso_link", u.ID, map[string]any{"issuer": id.Issuer, "by": "email"})
			s.log.Info("linked single sign-on identity by email", "user", u.Username)
			return s.syncSSORole(ctx, u, id.Groups)
		default:
			return nil, model.Errf(model.CodeConflict, "several accounts have your email address; ask an admin")
		}
	}

	if !o.AutoCreate {
		return nil, model.Errf(model.CodeForbidden, "there is no TossBox account for your login; ask an admin to create one")
	}
	st, err := s.Settings(ctx)
	if err != nil {
		return nil, err
	}
	name, err := s.freeUsername(ctx, id.Username, email)
	if err != nil {
		return nil, err
	}
	role := model.RoleUser
	if len(o.AdminGroups) > 0 && memberOf(id.Groups, o.AdminGroups) {
		role = model.RoleAdmin
	}
	u = &store.User{ID: uuid.NewString(), Username: name, Role: role, Quota: st.NewUserQuota, Email: email}
	if err := s.store.CreateUser(ctx, u); err != nil {
		return nil, err
	}
	if err := s.store.LinkIdentity(ctx, id.Issuer, id.Subject, u.ID, email); err != nil {
		// A concurrent first login won: use its user, drop ours.
		s.store.DeleteUser(ctx, u.ID)
		if errors.Is(err, store.ErrConflict) {
			return s.store.UserByIdentity(ctx, id.Issuer, id.Subject)
		}
		return nil, err
	}
	s.store.Audit(ctx, u.ID, "user.create", u.ID, map[string]any{"username": u.Username, "role": u.Role, "via": "sso"})
	s.log.Info("created user on first single sign-on login", "user", u.Username, "role", u.Role)
	return u, nil
}

// syncSSORole applies TOSSBOX_OIDC_ADMIN_GROUPS (the last admin is never demoted).
func (s *Service) syncSSORole(ctx context.Context, u *store.User, groups []string) (*store.User, error) {
	if len(s.cfg.OIDC.AdminGroups) == 0 {
		return u, nil
	}
	want := model.RoleUser
	if memberOf(groups, s.cfg.OIDC.AdminGroups) {
		want = model.RoleAdmin
	}
	if u.Role == want {
		return u, nil
	}
	if u.Role == model.RoleAdmin {
		if err := s.ensureOtherAdmin(ctx, u.ID); err != nil {
			s.log.Warn("not demoting the last admin", "user", u.Username)
			return u, nil
		}
	}
	u.Role = want
	if err := s.store.UpdateUser(ctx, u); err != nil {
		return nil, err
	}
	s.store.Audit(ctx, u.ID, "user.role_sync", u.ID, map[string]any{"role": want})
	return u, nil
}

// sanitizeUsername maps a claim to the allowed username characters.
func sanitizeUsername(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.', r == '@':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if len(out) > 56 {
		out = out[:56]
	}
	return out
}

// freeUsername picks an unused username from the claim (or the email's
// local part), adding -2, -3, ... if needed.
func (s *Service) freeUsername(ctx context.Context, claim, email string) (string, error) {
	base := sanitizeUsername(claim)
	if len(base) < 2 && email != "" {
		local, _, _ := strings.Cut(email, "@")
		base = sanitizeUsername(local)
	}
	if len(base) < 2 {
		base = "user"
	}
	for i := 1; i <= 100; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		if _, err := s.store.GetUserByUsername(ctx, name); errors.Is(err, store.ErrNotFound) {
			return name, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", model.Errf(model.CodeConflict, "no free username for %q", base)
}

// Seal encrypts and authenticates a short value (e.g. the single sign-on
// state cookie) with the dashboard's secret key.
func (s *Service) Seal(plain string) (string, error) { return s.box.Encrypt(plain) }

// Unseal reverses Seal; it fails for tampered values.
func (s *Service) Unseal(sealed string) (string, error) { return s.box.Decrypt(sealed) }
