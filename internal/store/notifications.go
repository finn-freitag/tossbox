package store

import (
	"context"
	"time"
)

// NotificationChannel row. UserID "" = global admin channel.
type NotificationChannel struct {
	ID     string
	UserID string
	Name   string
	Type   string // webhook | ntfy | email
	// Config holds non-secret settings: url (webhook), server + topic
	// (ntfy), address (email).
	Config map[string]string
	// SecretEnc is the encrypted webhook signing secret or ntfy access token.
	SecretEnc  string
	Events     []string
	Enabled    bool
	CreatedAt  time.Time
	LastSentAt *time.Time
	LastError  string
}

const channelCols = `id, coalesce(user_id::text, ''), name, type, config, secret_enc, events, enabled, created_at, last_sent_at, last_error`

func scanChannel(row interface{ Scan(...any) error }) (*NotificationChannel, error) {
	c := &NotificationChannel{}
	if err := row.Scan(&c.ID, &c.UserID, &c.Name, &c.Type, &c.Config, &c.SecretEnc, &c.Events, &c.Enabled, &c.CreatedAt, &c.LastSentAt, &c.LastError); err != nil {
		return nil, mapErr(err)
	}
	if c.Config == nil {
		c.Config = map[string]string{}
	}
	if c.Events == nil {
		c.Events = []string{}
	}
	return c, nil
}

func (s *Store) queryChannels(ctx context.Context, where string, args ...any) ([]*NotificationChannel, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+channelCols+` FROM notification_channels `+where+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*NotificationChannel{}
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func nullable(id string) any {
	if id == "" {
		return nil
	}
	return id
}

// CreateChannel inserts a channel.
func (s *Store) CreateChannel(ctx context.Context, c *NotificationChannel) error {
	if c.Events == nil {
		c.Events = []string{}
	}
	err := s.pool.QueryRow(ctx, `INSERT INTO notification_channels (id, user_id, name, type, config, secret_enc, events, enabled)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING created_at`,
		c.ID, nullable(c.UserID), c.Name, c.Type, c.Config, c.SecretEnc, c.Events, c.Enabled).Scan(&c.CreatedAt)
	return mapErr(err)
}

// UpdateChannel writes name, config, secret, events and enabled.
func (s *Store) UpdateChannel(ctx context.Context, c *NotificationChannel) error {
	tag, err := s.pool.Exec(ctx, `UPDATE notification_channels SET name=$2, config=$3, secret_enc=$4, events=$5, enabled=$6 WHERE id=$1`,
		c.ID, c.Name, c.Config, c.SecretEnc, c.Events, c.Enabled)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// GetChannel returns a channel of a user ("" = global channel).
func (s *Store) GetChannel(ctx context.Context, userID, id string) (*NotificationChannel, error) {
	return scanChannel(s.pool.QueryRow(ctx, `SELECT `+channelCols+` FROM notification_channels
		WHERE id=$1 AND user_id IS NOT DISTINCT FROM $2`, id, nullable(userID)))
}

// GetChannelByID returns any channel.
func (s *Store) GetChannelByID(ctx context.Context, id string) (*NotificationChannel, error) {
	return scanChannel(s.pool.QueryRow(ctx, `SELECT `+channelCols+` FROM notification_channels WHERE id=$1`, id))
}

// DeleteChannel deletes a channel of a user ("" = global channel).
func (s *Store) DeleteChannel(ctx context.Context, userID, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM notification_channels WHERE id=$1 AND user_id IS NOT DISTINCT FROM $2`, id, nullable(userID))
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListChannels returns the channels of a user ("" = the global channels).
func (s *Store) ListChannels(ctx context.Context, userID string) ([]*NotificationChannel, error) {
	if userID == "" {
		return s.queryChannels(ctx, `WHERE user_id IS NULL`)
	}
	return s.queryChannels(ctx, `WHERE user_id=$1`, userID)
}

// ListEnabledChannels returns the enabled channels of the given users and,
// if global is set, the enabled global channels.
func (s *Store) ListEnabledChannels(ctx context.Context, userIDs []string, global bool) ([]*NotificationChannel, error) {
	if userIDs == nil {
		userIDs = []string{}
	}
	return s.queryChannels(ctx, `WHERE enabled AND (user_id = ANY($1::uuid[]) OR ($2 AND user_id IS NULL))`, userIDs, global)
}

// RecordDelivery stores the outcome of the last delivery attempt.
func (s *Store) RecordDelivery(ctx context.Context, id string, errMsg string) error {
	if errMsg == "" {
		_, err := s.pool.Exec(ctx, `UPDATE notification_channels SET last_sent_at=now(), last_error='' WHERE id=$1`, id)
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE notification_channels SET last_error=$2 WHERE id=$1`, id, errMsg)
	return err
}

// ListDevicesExpiringSoon returns devices that expire within their owner's
// warning lead time and haven't been warned for their current deadline.
func (s *Store) ListDevicesExpiringSoon(ctx context.Context, now time.Time) ([]*Device, error) {
	return s.queryDevices(ctx, `WHERE d.expires_at IS NOT NULL AND NOT d.deleting AND d.expires_at > $1
		AND u.notify_expiry_lead_minutes > 0
		AND d.expires_at <= $1 + make_interval(mins => u.notify_expiry_lead_minutes)
		AND d.notified_expiry_at IS DISTINCT FROM d.expires_at`, now)
}

// MarkExpiryNotified records that the warning for this deadline was sent;
// false if it was recorded already (by a concurrent run).
func (s *Store) MarkExpiryNotified(ctx context.Context, id string, deadline time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE devices SET notified_expiry_at=$2 WHERE id=$1 AND notified_expiry_at IS DISTINCT FROM $2`, id, deadline)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// MarkReadyNotified records that "ready" was sent; false if it was already.
func (s *Store) MarkReadyNotified(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE devices SET notified_ready=true WHERE id=$1 AND NOT notified_ready`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// RearmReadyNotification makes the next "ready" status send a notification
// again (after a restore).
func (s *Store) RearmReadyNotification(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE devices SET notified_ready=false WHERE id=$1`, id)
	return err
}
