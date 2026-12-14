package core

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/finn-freitag/tossbox/internal/actiontoken"
	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/store"
	"github.com/google/uuid"
)

// MaxSharesPerDevice bounds the number of users a device is shared with.
const MaxSharesPerDevice = 50

// callerView adapts a full device view to the caller's role.
func (s *Service) callerView(ctx context.Context, p Principal, d *store.Device, role DeviceRole, v *DeviceView) *DeviceView {
	out := forRole(v, role, accessName(p, d, role))
	out.MaxTTLHours = s.ownerMaxTTL(ctx, d)
	return out
}

// ForCaller adapts a full device view (as returned by device actions) to
// the caller's role on the device.
func (s *Service) ForCaller(ctx context.Context, p Principal, v *DeviceView) *DeviceView {
	if v == nil {
		return nil
	}
	d, err := s.store.GetDevice(ctx, v.ID)
	if err != nil {
		return v
	}
	role, err := s.DeviceRoleOf(ctx, p, d)
	if err != nil || role == RoleNone {
		role = RoleViewer
	}
	return s.callerView(ctx, p, d, role, v)
}

// ListShares returns the shares of a device (owner and admins).
func (s *Service) ListShares(ctx context.Context, p Principal, id string) ([]store.DeviceShare, error) {
	d, err := s.GetDevice(ctx, p, id)
	if err != nil {
		return nil, err
	}
	return s.store.ListDeviceShares(ctx, d.ID)
}

// ShareRequest is the body of POST /api/devices/{id}/shares.
type ShareRequest struct {
	Username string `json:"username"`
	Role     string `json:"role"`
}

// ShareDevice shares a device with a user or changes their role (owner and
// admins). Shared devices count against the owner's quota only.
func (s *Service) ShareDevice(ctx context.Context, p Principal, id string, req ShareRequest) ([]store.DeviceShare, error) {
	d, err := s.GetDevice(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if d.Deleting {
		return nil, model.Errf(model.CodeConflict, "device is being deleted")
	}
	if _, ok := ParseShareRole(req.Role); !ok {
		return nil, model.Errf(model.CodeValidation, "role must be viewer, user or manager")
	}
	u, err := s.store.GetUserByUsername(ctx, strings.TrimSpace(req.Username))
	if errors.Is(err, store.ErrNotFound) {
		return nil, model.Errf(model.CodeNotFound, "user %q not found", strings.TrimSpace(req.Username))
	}
	if err != nil {
		return nil, err
	}
	if u.ID == d.OwnerID {
		return nil, model.Errf(model.CodeValidation, "the owner already has full access")
	}
	shares, err := s.store.ListDeviceShares(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	exists := false
	for _, x := range shares {
		exists = exists || x.UserID == u.ID
	}
	if !exists && len(shares) >= MaxSharesPerDevice {
		return nil, model.Errf(model.CodeQuotaExceeded, "a device can be shared with at most %d users", MaxSharesPerDevice)
	}
	if err := s.store.PutShare(ctx, d.ID, u.ID, req.Role, p.User.ID); err != nil {
		return nil, err
	}
	s.store.Audit(ctx, p.User.ID, "device.share", d.ID, map[string]any{"hostname": d.Hostname, "user": u.Username, "role": req.Role})
	s.publishDevice(ctx, d)
	return s.store.ListDeviceShares(ctx, d.ID)
}

// UnshareDevice removes a share. The owner and admins may remove any share;
// a recipient may remove their own (leave the device).
func (s *Service) UnshareDevice(ctx context.Context, p Principal, id, userID string) error {
	if _, err := uuid.Parse(userID); err != nil {
		return model.Errf(model.CodeNotFound, "share not found")
	}
	need := RoleOwner
	if userID == p.User.ID {
		need = RoleViewer
	}
	d, _, err := s.AuthorizeDevice(ctx, p, id, need)
	if err != nil {
		return err
	}
	if err := s.store.DeleteShare(ctx, d.ID, userID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return model.Errf(model.CodeNotFound, "share not found")
		}
		return err
	}
	s.store.Audit(ctx, p.User.ID, "device.unshare", d.ID, map[string]any{"hostname": d.Hostname, "user_id": userID})
	// The former recipient's UI drops the device.
	s.events.PublishTo("device_deleted", map[string]string{"id": d.ID}, userID)
	s.publishDevice(ctx, d)
	return nil
}

// publishShared sends role-adapted copies of a device view to the users it
// is shared with (admins get the full view anyway).
func (s *Service) publishShared(ctx context.Context, d *store.Device, v *DeviceView, shares []store.DeviceShare) {
	for _, sh := range shares {
		if sh.UserIsAdmin || sh.UserID == d.OwnerID {
			continue
		}
		role, ok := ParseShareRole(sh.Role)
		if !ok {
			continue
		}
		c := forRole(v, role, role.String())
		s.events.PublishTo("device", c, sh.UserID)
	}
}

// publishSharedDevice looks up the shares of a device and publishes to them.
func (s *Service) publishSharedDevice(ctx context.Context, d *store.Device, v *DeviceView) {
	shares, err := s.store.ListDeviceShares(ctx, d.ID)
	if err != nil {
		s.log.Debug("list device shares", "device", d.ID, "err", err)
		return
	}
	s.publishShared(ctx, d, v, shares)
}

// ---------------------------------------------------------------- extend

// MaxExtendHours bounds a single extension.
const MaxExtendHours = 24 * 30

// ExtendDevice postpones a device's expiry by hours (managers and up). The
// TTL counts from creation, so this adds hours to ttl_hours; the owner's
// max_ttl_hours applies (except for admins).
func (s *Service) ExtendDevice(ctx context.Context, p Principal, id string, hours int) (*DeviceView, error) {
	d, role, err := s.AuthorizeDevice(ctx, p, id, RoleManager)
	if err != nil {
		return nil, err
	}
	return s.extend(ctx, p, d, role, hours)
}

func (s *Service) extend(ctx context.Context, p Principal, d *store.Device, role DeviceRole, hours int) (*DeviceView, error) {
	if d.Deleting {
		return nil, model.Errf(model.CodeConflict, "device is being deleted")
	}
	if hours < 1 || hours > MaxExtendHours {
		return nil, model.Errf(model.CodeValidation, "hours must be between 1 and %d", MaxExtendHours)
	}
	if d.ExpiresAt == nil || d.TTLHours == 0 {
		return nil, model.Errf(model.CodeConflict, "the device doesn't expire")
	}
	ttl := d.TTLHours + hours
	if q := s.ownerMaxTTL(ctx, d); q > 0 && ttl > q && !p.IsAdmin() {
		left := q - d.TTLHours
		if left <= 0 {
			return nil, model.Errf(model.CodeQuotaExceeded, "the device already has the owner's maximum lifetime of %d hours", q)
		}
		return nil, model.Errf(model.CodeQuotaExceeded, "the device can be extended by at most %d more hours (the owner's maximum lifetime is %d hours)", left, q)
	}
	exp := d.CreatedAt.Add(time.Duration(ttl) * time.Hour).UTC()
	expp := &exp
	if err := s.store.UpdateDevice(ctx, d.ID, store.DeviceUpdate{TTLHours: &ttl, ExpiresAt: &expp}); err != nil {
		return nil, err
	}
	s.store.Audit(ctx, p.User.ID, "device.extend", d.ID, map[string]any{"hostname": d.Hostname, "hours": hours, "ttl_hours": ttl})
	d, err := s.store.GetDevice(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	return s.callerView(ctx, p, d, role, s.publishDevice(ctx, d)), nil
}

// ExtendLink is what a signed extend link would do (for its confirmation page).
type ExtendLink struct {
	Device    *store.Device
	User      *store.User
	Hours     int
	ExpiresAt time.Time
}

// errLinkUsed: the device's expiry changed since the link was made.
var errLinkUsed = model.Errf(model.CodeConflict, "this link was already used or the device's lifetime changed since; open the device in the dashboard")

// CheckExtendLink verifies a signed extend link: the signature, its
// lifetime, that its user still may extend the device and that the device
// still has the expiry the link was made for (so each link works once).
func (s *Service) CheckExtendLink(ctx context.Context, token string) (*ExtendLink, Principal, DeviceRole, error) {
	c, err := s.acc.signer.Verify(token, actiontoken.ActionExtend, time.Now())
	if err != nil {
		return nil, Principal{}, RoleNone, model.Errf(model.CodeUnauthorized, "this link is invalid or expired")
	}
	if _, err := uuid.Parse(c.UserID); err != nil {
		return nil, Principal{}, RoleNone, model.Errf(model.CodeUnauthorized, "this link is invalid or expired")
	}
	u, err := s.store.GetUser(ctx, c.UserID)
	if err != nil {
		return nil, Principal{}, RoleNone, model.Errf(model.CodeUnauthorized, "this link is invalid or expired")
	}
	p := Principal{User: u}
	d, role, err := s.AuthorizeDevice(ctx, p, c.DeviceID, RoleManager)
	if err != nil {
		return nil, p, role, err
	}
	if d.ExpiresAt == nil || d.ExpiresAt.Unix() != c.Deadline.Unix() || d.Deleting {
		return nil, p, role, errLinkUsed
	}
	return &ExtendLink{Device: d, User: u, Hours: c.Hours, ExpiresAt: *d.ExpiresAt}, p, role, nil
}

// ExtendByLink extends a device with a signed link.
func (s *Service) ExtendByLink(ctx context.Context, token string) (*DeviceView, error) {
	l, p, role, err := s.CheckExtendLink(ctx, token)
	if err != nil {
		return nil, err
	}
	s.createMu.Lock() // serialize concurrent uses of the same link
	defer s.createMu.Unlock()
	d, err := s.store.GetDevice(ctx, l.Device.ID)
	if err != nil {
		return nil, err
	}
	if d.ExpiresAt == nil || !d.ExpiresAt.Equal(l.ExpiresAt) {
		return nil, errLinkUsed
	}
	return s.extend(ctx, p, d, role, l.Hours)
}
