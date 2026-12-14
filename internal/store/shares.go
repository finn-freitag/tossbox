package store

import (
	"context"
	"time"
)

// DeviceShare grants a user (not the owner) access to a device.
type DeviceShare struct {
	DeviceID  string    `json:"-"`
	UserID    string    `json:"user_id"`
	Username  string    `json:"username"`
	Role      string    `json:"role"` // viewer | user | manager
	CreatedAt time.Time `json:"created_at"`
	// UserIsAdmin: the recipient is an admin (who sees every device anyway).
	UserIsAdmin bool `json:"-"`
}

const shareSelect = `SELECT s.device_id, s.user_id, u.username, s.role, s.created_at, u.role = 'admin'
	FROM device_shares s JOIN users u ON u.id = s.user_id`

func (s *Store) queryShares(ctx context.Context, where string, args ...any) ([]DeviceShare, error) {
	rows, err := s.pool.Query(ctx, shareSelect+" "+where+" ORDER BY lower(u.username)", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeviceShare{}
	for rows.Next() {
		var x DeviceShare
		if err := rows.Scan(&x.DeviceID, &x.UserID, &x.Username, &x.Role, &x.CreatedAt, &x.UserIsAdmin); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// PutShare creates or updates a share.
func (s *Store) PutShare(ctx context.Context, deviceID, userID, role, createdBy string) error {
	var by any
	if createdBy != "" {
		by = createdBy
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO device_shares (device_id, user_id, role, created_by) VALUES ($1,$2,$3,$4)
		ON CONFLICT (device_id, user_id) DO UPDATE SET role = EXCLUDED.role`, deviceID, userID, role, by)
	return mapErr(err)
}

// DeleteShare removes a share; ErrNotFound if there is none.
func (s *Store) DeleteShare(ctx context.Context, deviceID, userID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM device_shares WHERE device_id=$1 AND user_id=$2`, deviceID, userID)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListDeviceShares returns the shares of a device ordered by username.
func (s *Store) ListDeviceShares(ctx context.Context, deviceID string) ([]DeviceShare, error) {
	return s.queryShares(ctx, "WHERE s.device_id=$1", deviceID)
}

// ListSharesOfDevices returns the shares of several devices by device ID.
func (s *Store) ListSharesOfDevices(ctx context.Context, deviceIDs []string) (map[string][]DeviceShare, error) {
	out := map[string][]DeviceShare{}
	if len(deviceIDs) == 0 {
		return out, nil
	}
	l, err := s.queryShares(ctx, "WHERE s.device_id = ANY($1::uuid[])", deviceIDs)
	if err != nil {
		return nil, err
	}
	for _, x := range l {
		out[x.DeviceID] = append(out[x.DeviceID], x)
	}
	return out, nil
}

// ShareRole returns the role a user was given on a device; ErrNotFound if
// the device isn't shared with them.
func (s *Store) ShareRole(ctx context.Context, deviceID, userID string) (string, error) {
	var role string
	err := s.pool.QueryRow(ctx, `SELECT role FROM device_shares WHERE device_id=$1 AND user_id=$2`, deviceID, userID).Scan(&role)
	return role, mapErr(err)
}

// ListSharedDevices returns the devices shared with a user and the user's
// role per device ID.
func (s *Store) ListSharedDevices(ctx context.Context, userID string) ([]*Device, map[string]string, error) {
	devs, err := s.queryDevices(ctx, "WHERE d.id IN (SELECT device_id FROM device_shares WHERE user_id=$1)", userID)
	if err != nil {
		return nil, nil, err
	}
	roles := map[string]string{}
	rows, err := s.pool.Query(ctx, `SELECT device_id, role FROM device_shares WHERE user_id=$1`, userID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, role string
		if err := rows.Scan(&id, &role); err != nil {
			return nil, nil, err
		}
		roles[id] = role
	}
	return devs, roles, rows.Err()
}
