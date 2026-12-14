package core

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/store"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/ssh"
)

// UserView is the API representation of a user.
type UserView struct {
	ID        string      `json:"id"`
	Username  string      `json:"username"`
	Role      string      `json:"role"`
	SSHKeys   []string    `json:"ssh_keys"`
	ADBKeys   []string    `json:"adb_keys"`
	Quota     model.Quota `json:"quota"`
	Usage     model.Usage `json:"usage"`
	CreatedAt time.Time   `json:"created_at"`
	// Email is set by admins or taken from a verified single sign-on claim.
	Email string `json:"email"`
	// HasPassword: the user can log in with a local password.
	HasPassword bool `json:"has_password"`
	// SSO: the user has a linked single sign-on identity.
	SSO bool `json:"sso"`
	// Measured is what the user's devices actually use right now
	// (Usage is what they reserve). Only set for the caller's own view.
	Measured *MeasuredUsage `json:"measured,omitempty"`
	// Remaining is quota minus usage per limit; -1 = unlimited.
	Remaining *Remaining `json:"remaining,omitempty"`
}

// MeasuredUsage sums the measured usage of a user's devices.
type MeasuredUsage struct {
	RunningDevices int     `json:"running_devices"`
	MemoryUsedMB   int64   `json:"memory_used_mb"`
	StorageUsedMB  int64   `json:"storage_used_mb"`
	CPUCores       float64 `json:"cpu_cores"` // cores in use, summed over nodes
}

// Remaining is what the user may still allocate (-1 = unlimited).
type Remaining struct {
	Machines  int   `json:"machines"`
	VCPUs     int   `json:"vcpus"`
	RAMMB     int64 `json:"ram_mb"`
	StorageGB int64 `json:"storage_gb"`
	Phones    int   `json:"phones"`
	GPUs      int   `json:"gpus"`
}

func left[T int | int64](limit, used T) T {
	if limit <= 0 {
		return -1
	}
	return max(limit-used, 0)
}

// SelfView is UserView plus measured usage and remaining quota (/api/auth/me).
func (s *Service) SelfView(ctx context.Context, u *store.User) (*UserView, error) {
	v, err := s.UserView(ctx, u)
	if err != nil {
		return nil, err
	}
	devs, err := s.store.ListDevices(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	nodes := s.nodeIndex(ctx)
	m := &MeasuredUsage{}
	for _, d := range devs {
		dv := s.viewWith(d, nodes)
		if dv.State == "running" {
			m.RunningDevices++
		}
		m.MemoryUsedMB += dv.Usage.MemoryUsedMB
		m.StorageUsedMB += dv.Usage.StorageUsedMB
		m.CPUCores += dv.Usage.CPUCores
	}
	m.CPUCores = math.Round(m.CPUCores*100) / 100
	q, us := v.Quota, v.Usage
	v.Measured = m
	v.Remaining = &Remaining{
		Machines: left(q.MaxMachines, us.Machines), VCPUs: left(q.MaxVCPUs, us.VCPUs),
		RAMMB: left(q.MaxRAMMB, us.RAMMB), StorageGB: left(q.MaxStorageGB, us.StorageGB),
		Phones: left(q.MaxPhones, us.Phones), GPUs: left(q.MaxGPUs, us.GPUs),
	}
	return v, nil
}

// HashPassword hashes a password with bcrypt.
func HashPassword(pw string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	return string(b), err
}

// CheckPassword compares a bcrypt hash with a password.
func CheckPassword(hash, pw string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

func validatePassword(pw string) error {
	if len(pw) < 8 {
		return model.Errf(model.CodeValidation, "password must have at least 8 characters")
	}
	if len(pw) > 72 {
		return model.Errf(model.CodeValidation, "password must have at most 72 characters")
	}
	return nil
}

func validateUsername(u string) error {
	if len(u) < 2 || len(u) > 64 {
		return model.Errf(model.CodeValidation, "username must have 2-64 characters")
	}
	for _, r := range u {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' || r == '@') {
			return model.Errf(model.CodeValidation, "username may only contain letters, digits and - _ . @")
		}
	}
	return nil
}

func validateQuota(q model.Quota) error {
	if q.MaxMachines < 0 || q.MaxVCPUs < 0 || q.MaxRAMMB < 0 || q.MaxStorageGB < 0 || q.MaxPhones < 0 || q.MaxTTLHours < 0 {
		return model.Errf(model.CodeValidation, "quota values must be >= 0")
	}
	for _, e := range q.AllowedExposures {
		if !model.Allows(model.Exposures, e) {
			return model.Errf(model.CodeValidation, "unknown exposure %q", e)
		}
	}
	return nil
}

// UserView returns the view of a user including usage.
func (s *Service) UserView(ctx context.Context, u *store.User) (*UserView, error) {
	usage, err := s.Usage(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	sso, _ := s.store.UserHasIdentity(ctx, u.ID)
	return &UserView{ID: u.ID, Username: u.Username, Role: u.Role, SSHKeys: u.SSHKeys, ADBKeys: u.ADBKeys, Quota: u.Quota.Normalize(), Usage: usage, CreatedAt: u.CreatedAt,
		Email: u.Email, HasPassword: u.HasPassword(), SSO: sso}, nil
}

// ListUsers returns all users (admin).
func (s *Service) ListUsers(ctx context.Context) ([]*UserView, error) {
	users, err := s.store.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	devs, err := s.store.ListDevices(ctx, "")
	if err != nil {
		return nil, err
	}
	byOwner := map[string][]*store.Device{}
	for _, d := range devs {
		byOwner[d.OwnerID] = append(byOwner[d.OwnerID], d)
	}
	sso, err := s.store.UsersWithIdentity(ctx)
	if err != nil {
		return nil, err
	}
	out := []*UserView{}
	for _, u := range users {
		out = append(out, &UserView{ID: u.ID, Username: u.Username, Role: u.Role, SSHKeys: u.SSHKeys, ADBKeys: u.ADBKeys, Quota: u.Quota, Usage: usageOf(byOwner[u.ID]), CreatedAt: u.CreatedAt,
			Email: u.Email, HasPassword: u.HasPassword(), SSO: sso[u.ID]})
	}
	return out, nil
}

// CreateUserRequest is the body of POST /api/users.
type CreateUserRequest struct {
	Username string      `json:"username"`
	Password string      `json:"password"`
	Role     string      `json:"role"`
	Quota    model.Quota `json:"quota"`
	// Email (optional) links the user's first single sign-on login.
	Email string `json:"email"`
}

// normalizeEmail validates an optional email address.
func normalizeEmail(e string) (string, error) {
	e = strings.TrimSpace(e)
	if e == "" {
		return "", nil
	}
	if len(e) > 254 || strings.ContainsAny(e, " \r\n<>,;") || strings.Count(e, "@") != 1 || strings.HasPrefix(e, "@") || strings.HasSuffix(e, "@") {
		return "", model.Errf(model.CodeValidation, "invalid email address")
	}
	return e, nil
}

// CreateUser creates a user (admin).
func (s *Service) CreateUser(ctx context.Context, p Principal, req CreateUserRequest) (*UserView, error) {
	req.Username = strings.TrimSpace(req.Username)
	if err := validateUsername(req.Username); err != nil {
		return nil, err
	}
	// Without single sign-on every user needs a password; with it, users
	// may be created without one (they log in via the identity provider).
	if req.Password != "" || !s.cfg.OIDC.Enabled() {
		if err := validatePassword(req.Password); err != nil {
			return nil, err
		}
	}
	email, err := normalizeEmail(req.Email)
	if err != nil {
		return nil, err
	}
	if req.Role == "" {
		req.Role = model.RoleUser
	}
	if req.Role != model.RoleUser && req.Role != model.RoleAdmin {
		return nil, model.Errf(model.CodeValidation, "role must be admin or user")
	}
	if err := validateQuota(req.Quota); err != nil {
		return nil, err
	}
	hash := ""
	if req.Password != "" {
		if hash, err = HashPassword(req.Password); err != nil {
			return nil, err
		}
	}
	if _, err := s.store.GetUserByUsername(ctx, req.Username); err == nil {
		return nil, model.Errf(model.CodeConflict, "username already exists")
	}
	u := &store.User{ID: uuid.NewString(), Username: req.Username, PasswordHash: hash, Role: req.Role, Quota: req.Quota, Email: email}
	if err := s.store.CreateUser(ctx, u); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, model.Errf(model.CodeConflict, "username already exists")
		}
		return nil, err
	}
	s.store.Audit(ctx, p.User.ID, "user.create", u.ID, map[string]any{"username": u.Username, "role": u.Role})
	return s.UserView(ctx, u)
}

// UpdateUserRequest is the body of PATCH /api/users/{id}.
type UpdateUserRequest struct {
	Password *string      `json:"password"`
	Role     *string      `json:"role"`
	Quota    *model.Quota `json:"quota"`
	Email    *string      `json:"email"`
}

// UpdateUser changes password, role or quota (admin).
func (s *Service) UpdateUser(ctx context.Context, p Principal, id string, req UpdateUserRequest) (*UserView, error) {
	u, err := s.getUser(ctx, id)
	if err != nil {
		return nil, err
	}
	if req.Password != nil {
		if err := validatePassword(*req.Password); err != nil {
			return nil, err
		}
		if u.PasswordHash, err = HashPassword(*req.Password); err != nil {
			return nil, err
		}
	}
	if req.Role != nil {
		if *req.Role != model.RoleUser && *req.Role != model.RoleAdmin {
			return nil, model.Errf(model.CodeValidation, "role must be admin or user")
		}
		if u.Role == model.RoleAdmin && *req.Role != model.RoleAdmin {
			if err := s.ensureOtherAdmin(ctx, u.ID); err != nil {
				return nil, err
			}
		}
		u.Role = *req.Role
	}
	if req.Quota != nil {
		if err := validateQuota(*req.Quota); err != nil {
			return nil, err
		}
		u.Quota = *req.Quota
	}
	if req.Email != nil {
		if u.Email, err = normalizeEmail(*req.Email); err != nil {
			return nil, err
		}
	}
	if err := s.store.UpdateUser(ctx, u); err != nil {
		return nil, err
	}
	if req.Password != nil {
		s.store.DeleteUserSessions(ctx, u.ID, "")
	}
	s.store.Audit(ctx, p.User.ID, "user.update", u.ID, nil)
	return s.UserView(ctx, u)
}

func (s *Service) ensureOtherAdmin(ctx context.Context, exceptID string) error {
	users, err := s.store.ListUsers(ctx)
	if err != nil {
		return err
	}
	for _, x := range users {
		if x.ID != exceptID && x.Role == model.RoleAdmin {
			return nil
		}
	}
	return model.Errf(model.CodeConflict, "at least one admin must remain")
}

func (s *Service) getUser(ctx context.Context, id string) (*store.User, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, model.Errf(model.CodeNotFound, "user not found")
	}
	u, err := s.store.GetUser(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, model.Errf(model.CodeNotFound, "user not found")
	}
	return u, err
}

// GetUser returns one user (admin).
func (s *Service) GetUser(ctx context.Context, id string) (*UserView, error) {
	u, err := s.getUser(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.UserView(ctx, u)
}

// DeleteUser deletes a user without devices (admin).
func (s *Service) DeleteUser(ctx context.Context, p Principal, id string) error {
	u, err := s.getUser(ctx, id)
	if err != nil {
		return err
	}
	if u.ID == p.User.ID {
		return model.Errf(model.CodeConflict, "you can't delete yourself")
	}
	if u.Role == model.RoleAdmin {
		if err := s.ensureOtherAdmin(ctx, u.ID); err != nil {
			return err
		}
	}
	if err := s.store.DeleteUser(ctx, id); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return model.Errf(model.CodeConflict, "user still owns devices, off-node backups or templates")
		}
		return err
	}
	s.store.Audit(ctx, p.User.ID, "user.delete", id, map[string]any{"username": u.Username})
	return nil
}

// SetSSHKeys replaces the caller's SSH keys.
func (s *Service) SetSSHKeys(ctx context.Context, p Principal, keys []string) (*UserView, error) {
	clean := []string{}
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		// Exactly one authorized_keys line: keys end up in cloud-init and
		// Windows provisioning scripts, so no options or extra lines.
		pub, comment, opts, rest, err := ssh.ParseAuthorizedKey([]byte(k))
		if err != nil || len(opts) > 0 || len(rest) > 0 || strings.ContainsAny(k, "\r\n") {
			return nil, model.Errf(model.CodeValidation, "invalid SSH public key: %.30s…", k)
		}
		line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
		if comment = strings.TrimSpace(comment); comment != "" {
			line += " " + comment
		}
		clean = append(clean, line)
	}
	u := p.User
	u.SSHKeys = clean
	if err := s.store.UpdateUser(ctx, u); err != nil {
		return nil, err
	}
	return s.UserView(ctx, u)
}

// SetADBKeys replaces the caller's adb public keys (content of
// ~/.android/adbkey.pub). They are copied to Android devices created later.
func (s *Service) SetADBKeys(ctx context.Context, p Principal, keys []string) (*UserView, error) {
	clean := []string{}
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		norm, err := parseADBKey(k)
		if err != nil {
			return nil, model.Errf(model.CodeValidation, "invalid adb public key (expected the content of ~/.android/adbkey.pub): %.30s…", k)
		}
		clean = append(clean, norm)
	}
	if len(clean) > 20 {
		return nil, model.Errf(model.CodeValidation, "at most 20 adb keys")
	}
	u := p.User
	u.ADBKeys = clean
	if err := s.store.UpdateUser(ctx, u); err != nil {
		return nil, err
	}
	return s.UserView(ctx, u)
}

// parseADBKey validates "<base64 Android RSA public key> [comment]": the
// decoded key is (modulus words, n0inv, modulus, rr, exponent) as uint32s.
func parseADBKey(line string) (string, error) {
	if strings.ContainsAny(line, "\r\n\x00") {
		return "", errors.New("multi-line key")
	}
	b64, comment, _ := strings.Cut(line, " ")
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) < 12 {
		return "", errors.New("not base64")
	}
	words := int(binary.LittleEndian.Uint32(raw))
	if words < 64 || words > 128 || len(raw) != 12+8*words {
		return "", errors.New("unsupported key size")
	}
	if comment = strings.TrimSpace(comment); comment != "" {
		return b64 + " " + comment, nil
	}
	return b64, nil
}

// ChangePassword changes the caller's password and ends their other sessions.
func (s *Service) ChangePassword(ctx context.Context, p Principal, current, next, keepSessionHash string) error {
	if !p.User.HasPassword() {
		return model.Errf(model.CodeConflict, "you sign in with single sign-on and have no password; an admin can set one")
	}
	if !CheckPassword(p.User.PasswordHash, current) {
		return model.Errf(model.CodeValidation, "current password is wrong")
	}
	if err := validatePassword(next); err != nil {
		return err
	}
	hash, err := HashPassword(next)
	if err != nil {
		return err
	}
	p.User.PasswordHash = hash
	if err := s.store.UpdateUser(ctx, p.User); err != nil {
		return err
	}
	return s.store.DeleteUserSessions(ctx, p.User.ID, keepSessionHash)
}

// EnsureAdmin creates the initial admin user if there are no users yet.
func (s *Service) EnsureAdmin(ctx context.Context, username, password string) (bool, error) {
	n, err := s.store.CountUsers(ctx)
	if err != nil || n > 0 {
		return false, err
	}
	if password == "" {
		return false, errors.New("no users exist yet: set TOSSBOX_ADMIN_PASSWORD to create the initial admin")
	}
	hash, err := HashPassword(password)
	if err != nil {
		return false, err
	}
	return true, s.store.CreateUser(ctx, &store.User{ID: uuid.NewString(), Username: username, PasswordHash: hash, Role: model.RoleAdmin})
}

// Settings returns the current settings.
func (s *Service) Settings(ctx context.Context) (model.Settings, error) {
	st, err := s.store.GetSettings(ctx)
	st.NewUserQuota = st.NewUserQuota.Normalize()
	return st, err
}

// UpdateSettings validates and stores settings (admin).
func (s *Service) UpdateSettings(ctx context.Context, p Principal, st model.Settings) (model.Settings, error) {
	if err := st.Validate(); err != nil {
		return st, err
	}
	if err := validateQuota(st.NewUserQuota); err != nil {
		return st, model.Errf(model.CodeValidation, "new_user_quota: %v", err)
	}
	st.NewUserQuota = st.NewUserQuota.Normalize()
	defer s.refreshNotifySettings(ctx)
	if err := s.store.PutSettings(ctx, st); err != nil {
		return st, err
	}
	s.settingsMu.Lock()
	s.settingsAt = time.Time{} // views re-read the settings
	s.settingsMu.Unlock()
	s.store.Audit(ctx, p.User.ID, "settings.update", "", st)
	return st, nil
}
