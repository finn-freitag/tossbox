package core

import (
	"context"
	"errors"

	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/store"
	"github.com/google/uuid"
)

// DeviceRole is what a principal may do with a device. Roles are ordered:
// each includes the rights of the ones before it.
//
//	viewer   see the device's status (no credentials, no connection info)
//	user     + credentials and connection info, console (Guacamole), RDP/SSH
//	         files, power on/off
//	manager  + extend the TTL, rename, allowlist, backups (create, restore,
//	         delete, schedule), reset the password
//	owner    + delete, share, set the TTL freely (the owner and admins)
type DeviceRole int

// Device roles.
const (
	RoleNone DeviceRole = iota
	RoleViewer
	RoleUser
	RoleManager
	RoleOwner
)

// Share role names (device_shares.role).
const (
	ShareViewer  = "viewer"
	ShareUser    = "user"
	ShareManager = "manager"
)

func (r DeviceRole) String() string {
	switch r {
	case RoleViewer:
		return ShareViewer
	case RoleUser:
		return ShareUser
	case RoleManager:
		return ShareManager
	case RoleOwner:
		return "owner"
	}
	return "none"
}

// ParseShareRole parses a share role (viewer, user, manager).
func ParseShareRole(s string) (DeviceRole, bool) {
	switch s {
	case ShareViewer:
		return RoleViewer, true
	case ShareUser:
		return RoleUser, true
	case ShareManager:
		return RoleManager, true
	}
	return RoleNone, false
}

// DeviceRoleOf returns the principal's role on a device: owner for the
// owner and admins, the share role for share recipients, else none.
func (s *Service) DeviceRoleOf(ctx context.Context, p Principal, d *store.Device) (DeviceRole, error) {
	if p.User == nil {
		return RoleNone, nil
	}
	if p.IsAdmin() || d.OwnerID == p.User.ID {
		return RoleOwner, nil
	}
	role, err := s.store.ShareRole(ctx, d.ID, p.User.ID)
	if errors.Is(err, store.ErrNotFound) {
		return RoleNone, nil
	}
	if err != nil {
		return RoleNone, err
	}
	r, _ := ParseShareRole(role)
	return r, nil
}

// AuthorizeDevice loads a device and checks that the principal has at
// least the role need on it. Every device endpoint must go through this
// (or GetDevice, which needs RoleOwner). Callers without any access get
// not_found (devices of others stay invisible); callers with a lower role
// get forbidden.
func (s *Service) AuthorizeDevice(ctx context.Context, p Principal, id string, need DeviceRole) (*store.Device, DeviceRole, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, RoleNone, model.Errf(model.CodeNotFound, "device not found")
	}
	d, err := s.store.GetDevice(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, RoleNone, model.Errf(model.CodeNotFound, "device not found")
	}
	if err != nil {
		return nil, RoleNone, err
	}
	role, err := s.DeviceRoleOf(ctx, p, d)
	if err != nil {
		return nil, RoleNone, err
	}
	if role == RoleNone {
		return nil, RoleNone, model.Errf(model.CodeNotFound, "device not found")
	}
	if role < need {
		return nil, role, model.Errf(model.CodeForbidden, "the device is shared with you as %s; this needs %s access", role, need)
	}
	return d, role, nil
}

// GetDevice returns a device the principal owns (or any device for admins).
// Shared users are refused; use AuthorizeDevice to allow them.
func (s *Service) GetDevice(ctx context.Context, p Principal, id string) (*store.Device, error) {
	d, _, err := s.AuthorizeDevice(ctx, p, id, RoleOwner)
	return d, err
}

// accessName is the caller's access as shown in the device view.
func accessName(p Principal, d *store.Device, role DeviceRole) string {
	if role == RoleOwner && p.User != nil && d.OwnerID != p.User.ID && p.IsAdmin() {
		return "admin"
	}
	return role.String()
}

// forRole adapts a full device view to a role: share recipients see
// shared=true, viewers see no credentials or connection details, only
// managers and up see management actions (backups, off-node copies) as
// supported, and resize / save as template stay with the owner.
func forRole(v *DeviceView, role DeviceRole, access string) *DeviceView {
	c := *v
	c.Access = access
	c.Shares = nil
	if role == RoleOwner {
		return &c
	}
	c.Shared = true
	// Share recipients see the folder as a label only.
	if c.Folder != nil {
		c.Folder = &FolderRef{Name: c.Folder.Name}
	}
	// Resize and save-as-template are for the owner (and admins), moves
	// for admins: share recipients see their state but not the actions.
	c.Resize.Capabilities = model.ResizeCapabilities{}
	c.ImageCapture = false
	if role < RoleManager {
		c.PasswordReset.Supported = false
		c.Backups.Supported = false
		c.Backups.ExportSupported = false
	}
	if role < RoleUser {
		c.Services = make([]ServiceView, len(v.Services))
		for i, sv := range v.Services {
			c.Services[i] = ServiceView{Name: sv.Name, Port: sv.Port, InternalPort: sv.InternalPort}
		}
		c.InternalIP = ""
		c.Allowlist = []string{}
		c.Params = map[string]string{}
		c.Backups.Items = nil
		c.Backups.Restore = RestoreView{}
	}
	if c.Backups.Items == nil {
		c.Backups.Items = []store.Backup{}
	}
	return &c
}
