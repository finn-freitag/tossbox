package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Backup states.
const (
	BackupPending  = "pending"
	BackupCreating = "creating"
	BackupReady    = "ready"
	BackupFailed   = "failed"
)

// Backup row (a backup of a device, stored on its node).
type Backup struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Scheduled  bool       `json:"scheduled"`
	State      string     `json:"state"`
	Message    string     `json:"message"`
	Error      string     `json:"error"`
	SizeMB     int64      `json:"size_mb"`
	CreatedAt  time.Time  `json:"created_at"`
	CapturedAt *time.Time `json:"captured_at"`
}

// Backup returns the device's backup with that id or nil.
func (d *Device) Backup(id string) *Backup {
	for i := range d.Backups {
		if d.Backups[i].ID == id {
			return &d.Backups[i]
		}
	}
	return nil
}

// InsertBackup adds a requested backup and bumps the device revision.
// ErrNotFound if the device doesn't exist or is being deleted.
func (s *Store) InsertBackup(ctx context.Context, deviceID string, b Backup) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE devices SET revision=revision+1, updated_at=now() WHERE id=$1 AND NOT deleting`, deviceID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		_, err = tx.Exec(ctx, `INSERT INTO device_backups (id, device_id, name, scheduled, state) VALUES ($1, $2, $3, $4, $5)`,
			b.ID, deviceID, b.Name, b.Scheduled, BackupPending)
		return err
	})
}

// DeleteBackup removes a backup (the node deletes its data once it gets the
// new spec) and bumps the device revision.
func (s *Store) DeleteBackup(ctx context.Context, deviceID, backupID string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM device_backups WHERE id=$1 AND device_id=$2`, backupID, deviceID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		_, err = tx.Exec(ctx, `UPDATE devices SET revision=revision+1, updated_at=now() WHERE id=$1`, deviceID)
		return err
	})
}

// RequestRestore asks the node to reset the device to a backup: bumps the
// restore revision and the spec revision.
func (s *Store) RequestRestore(ctx context.Context, deviceID, backupID string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE devices SET restore_revision=restore_revision+1, restore_backup_id=$2, restore_error='',
		revision=revision+1, updated_at=now() WHERE id=$1 AND NOT deleting`, deviceID, backupID)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// BackupStatus is a node-reported backup state.
type BackupStatus struct {
	ID         string
	State      string
	Message    string
	Error      string
	SizeMB     int64
	CapturedAt *time.Time
}

// UpdateBackupStatuses stores node-reported states of the device's backups
// (unknown ids are ignored).
func (s *Store) UpdateBackupStatuses(ctx context.Context, deviceID string, sts []BackupStatus) error {
	if len(sts) == 0 {
		return nil
	}
	b := &pgx.Batch{}
	for _, st := range sts {
		b.Queue(`UPDATE device_backups SET state=$3, message=$4, error=$5, size_mb=$6, captured_at=coalesce($7, captured_at)
			WHERE id=$1 AND device_id=$2 AND (state, message, error, size_mb) IS DISTINCT FROM ($3, $4, $5, $6)`,
			st.ID, deviceID, st.State, st.Message, st.Error, st.SizeMB, st.CapturedAt)
	}
	return s.pool.SendBatch(ctx, b).Close()
}

// SetBackupSchedule stores the device's backup schedule.
func (s *Store) SetBackupSchedule(ctx context.Context, deviceID string, intervalHours, keep int, next *time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE devices SET backup_interval_hours=$2, backup_keep=$3, backup_next_at=$4, updated_at=now()
		WHERE id=$1 AND NOT deleting`, deviceID, intervalHours, keep, next)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListDueBackupSchedules returns devices whose scheduled backup is due.
func (s *Store) ListDueBackupSchedules(ctx context.Context, now time.Time) ([]*Device, error) {
	return s.queryDevices(ctx, `WHERE d.backup_interval_hours > 0 AND d.backup_next_at <= $1 AND NOT d.deleting`, now)
}

func (s *Store) tx(ctx context.Context, fn func(pgx.Tx) error) error {
	return mapErr(pgx.BeginFunc(ctx, s.pool, fn))
}
