package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Move states.
const (
	MoveQueued    = "queued"    // waiting for a free slot on the source node
	MoveExporting = "exporting" // source: stop + final backup uploaded off the node
	MoveRestoring = "restoring" // target: device created from the backup
	MoveDone      = "done"
	MoveFailed    = "failed"    // rolled back
	MoveCancelled = "cancelled" // rolled back on request
)

// Move row (device_moves).
type Move struct {
	ID               string
	DeviceID         string
	SourceNodeID     string
	TargetNodeID     string
	State            string
	Drain            bool
	PrevPower        string
	BackupID         string
	ArtifactID       string
	RestoreRevision  int64
	Message          string
	Error            string
	TargetState      string
	TargetReady      bool
	TargetRestoreRev int64
	TargetRestoreErr string
	RequestedBy      string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	PhaseAt          time.Time
}

// Active reports whether the move is still running.
func (m *Move) Active() bool {
	return m.State == MoveQueued || m.State == MoveExporting || m.State == MoveRestoring
}

const moveCols = `id, device_id, source_node_id, target_node_id, state, drain, prev_power, coalesce(backup_id::text, ''),
	coalesce(artifact_id::text, ''), restore_revision, message, error, target_state, target_ready, target_restore_rev,
	target_restore_err, coalesce(requested_by::text, ''), created_at, updated_at, phase_at`

func scanMove(row interface{ Scan(...any) error }) (*Move, error) {
	m := &Move{}
	err := row.Scan(&m.ID, &m.DeviceID, &m.SourceNodeID, &m.TargetNodeID, &m.State, &m.Drain, &m.PrevPower, &m.BackupID,
		&m.ArtifactID, &m.RestoreRevision, &m.Message, &m.Error, &m.TargetState, &m.TargetReady, &m.TargetRestoreRev,
		&m.TargetRestoreErr, &m.RequestedBy, &m.CreatedAt, &m.UpdatedAt, &m.PhaseAt)
	return m, mapErr(err)
}

func (s *Store) queryMoves(ctx context.Context, where string, args ...any) ([]*Move, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+moveCols+` FROM device_moves `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Move{}
	for rows.Next() {
		m, err := scanMove(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// InsertMove creates a queued move (ErrConflict if the device already moves).
func (s *Store) InsertMove(ctx context.Context, m *Move) error {
	m.State = MoveQueued
	return mapErr(s.pool.QueryRow(ctx, `INSERT INTO device_moves (id, device_id, source_node_id, target_node_id, state, drain, prev_power, requested_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING created_at, updated_at, phase_at`,
		m.ID, m.DeviceID, m.SourceNodeID, m.TargetNodeID, m.State, m.Drain, m.PrevPower, nullID(m.RequestedBy)).Scan(&m.CreatedAt, &m.UpdatedAt, &m.PhaseAt))
}

// GetMove by id.
func (s *Store) GetMove(ctx context.Context, id string) (*Move, error) {
	return scanMove(s.pool.QueryRow(ctx, `SELECT `+moveCols+` FROM device_moves WHERE id=$1`, id))
}

// ActiveMove returns the running move of a device (ErrNotFound if none).
func (s *Store) ActiveMove(ctx context.Context, deviceID string) (*Move, error) {
	return scanMove(s.pool.QueryRow(ctx, `SELECT `+moveCols+` FROM device_moves WHERE device_id=$1 AND state IN ('queued', 'exporting', 'restoring')`, deviceID))
}

// ListActiveMoves returns all running moves, oldest first.
func (s *Store) ListActiveMoves(ctx context.Context) ([]*Move, error) {
	return s.queryMoves(ctx, `WHERE state IN ('queued', 'exporting', 'restoring') ORDER BY created_at, id`)
}

// ListMoves returns recent moves (nodeID "" = all) of the last days.
func (s *Store) ListMoves(ctx context.Context, nodeID string, since time.Time) ([]*Move, error) {
	if nodeID == "" {
		return s.queryMoves(ctx, `WHERE created_at > $1 OR state IN ('queued', 'exporting', 'restoring') ORDER BY created_at DESC, id`, since)
	}
	return s.queryMoves(ctx, `WHERE (source_node_id=$1 OR target_node_id=$1) AND (created_at > $2 OR state IN ('queued', 'exporting', 'restoring'))
		ORDER BY created_at DESC, id`, nodeID, since)
}

// SetMoveState changes state, message and error (and the phase start when
// the state changes).
func (s *Store) SetMoveState(ctx context.Context, id, state, message, errMsg string) error {
	_, err := s.pool.Exec(ctx, `UPDATE device_moves SET phase_at = CASE WHEN state <> $2 THEN now() ELSE phase_at END,
		state=$2, message=$3, error=$4, updated_at=now() WHERE id=$1`, id, state, message, errMsg)
	return mapErr(err)
}

// StartMoveRestore enters the restoring phase with the target's restore revision.
func (s *Store) StartMoveRestore(ctx context.Context, id string, revision int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE device_moves SET state='restoring', restore_revision=$2, message='Restoring on the target node',
		phase_at=now(), updated_at=now() WHERE id=$1 AND state='exporting'`, id, revision)
	return mapErr(err)
}

// SetMoveTargetStatus stores the status the target node reports.
func (s *Store) SetMoveTargetStatus(ctx context.Context, id, state string, ready bool, restoreRev int64, restoreErr, message string) error {
	_, err := s.pool.Exec(ctx, `UPDATE device_moves SET target_state=$2, target_ready=$3, target_restore_rev=$4, target_restore_err=$5,
		message=$6, updated_at=now() WHERE id=$1`, id, state, ready, restoreRev, restoreErr, message)
	return mapErr(err)
}

// StartMoveExport begins a move on the source node in one transaction: the
// device is powered off, an internal backup with an export to the given
// artifact is added, the move enters "exporting".
func (s *Store) StartMoveExport(ctx context.Context, m *Move, backupID string, a *Artifact) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		// The move must still be queued (it may have been rolled back).
		if err := claimMoveState(ctx, tx, m.ID, MoveQueued); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE devices SET power='stopped', restart_pending=false, revision=revision+1, updated_at=now()
			WHERE id=$1 AND node_id=$2 AND NOT deleting`, m.DeviceID, m.SourceNodeID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if err := insertArtifact(ctx, tx, a); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO device_backups (id, device_id, name, state, artifact_id, node_id, internal)
			VALUES ($1, $2, 'Move', 'pending', $3, $4, true)`, backupID, m.DeviceID, a.ID, m.SourceNodeID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE device_moves SET state='exporting', backup_id=$2, artifact_id=$3,
			message='Stopping and backing up on the source node', phase_at=now(), updated_at=now() WHERE id=$1 AND state='queued'`, m.ID, backupID, a.ID)
		return err
	})
}

// CutoverMove makes the target node the device's node: the device row
// moves (routing follows), its power and restore state become what the
// target applied, the source's local backups are forgotten (the source
// deletes them with the device) and the move is done.
func (s *Store) CutoverMove(ctx context.Context, m *Move) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if err := claimMoveState(ctx, tx, m.ID, MoveRestoring); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE devices SET node_id=$2, power=$3, restore_revision=$4, restore_applied_revision=$4,
			restore_backup_id='', restore_artifact_id=NULL, restore_error='', state=coalesce(nullif($5, ''), state), ready=$6,
			applied_resources=NULL, resources_pending=false, resize_error='', revision=revision+1, updated_at=now()
			WHERE id=$1 AND node_id=$7`, m.DeviceID, m.TargetNodeID, m.PrevPower, m.RestoreRevision, m.TargetState, m.TargetReady, m.SourceNodeID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, `DELETE FROM device_backups WHERE device_id=$1 AND (node_id=$2 OR node_id IS NULL)`, m.DeviceID, m.SourceNodeID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE device_moves SET state='done', message='Moved', error='', phase_at=now(), updated_at=now() WHERE id=$1 AND state='restoring'`, m.ID)
		return err
	})
}

// RollbackMove ends a move that didn't complete: the device stays on the
// source with its previous power state, the move backup is dropped.
func (s *Store) RollbackMove(ctx context.Context, m *Move, state, errMsg string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		// Conditional on the state the caller saw: if the move has advanced
		// meanwhile, nothing is touched and the caller must re-read.
		if err := claimMoveState(ctx, tx, m.ID, m.State); err != nil {
			return err
		}
		if m.State != MoveQueued {
			if _, err := tx.Exec(ctx, `UPDATE devices SET power=$3, revision=revision+1, updated_at=now() WHERE id=$1 AND node_id=$2`,
				m.DeviceID, m.SourceNodeID, m.PrevPower); err != nil {
				return err
			}
		}
		if m.BackupID != "" {
			if _, err := tx.Exec(ctx, `DELETE FROM device_backups WHERE id=$1`, m.BackupID); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE device_moves SET state=$2, error=$3, message='', phase_at=now(), updated_at=now() WHERE id=$1 AND state=$4`, m.ID, state, errMsg, m.State)
		return err
	})
}

// SetNodeDraining marks a node as draining (no new devices) or not.
func (s *Store) SetNodeDraining(ctx context.Context, id string, draining bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE nodes SET draining=$2 WHERE id=$1`, id, draining)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ErrMoveChanged is returned when a move isn't in the state the caller
// expected any more (it advanced or ended concurrently).
var ErrMoveChanged = fmt.Errorf("%w: the move changed state", ErrConflict)

// claimMoveState locks the move row and checks it is in the expected state.
func claimMoveState(ctx context.Context, tx pgx.Tx, id, expected string) error {
	var state string
	if err := tx.QueryRow(ctx, `SELECT state FROM device_moves WHERE id=$1 FOR UPDATE`, id).Scan(&state); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if state != expected {
		return ErrMoveChanged
	}
	return nil
}
