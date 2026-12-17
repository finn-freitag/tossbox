package store

import (
	"context"
	"time"

	"github.com/finn-freitag/tossbox/internal/model"
)

// Folder groups the devices of one user.
type Folder struct {
	ID        string
	OwnerID   string
	OwnerName string // joined
	Name      string
	Color     string
	// Priority is the default priority of the folder's devices (nil = none).
	Priority  *model.Priority
	SortOrder int
	CreatedAt time.Time
	// Devices in the folder (counted when listing).
	Devices int
}

const folderSelect = `SELECT f.id, f.owner_id, u.username, f.name, f.color, f.priority, f.sort_order, f.created_at,
	(SELECT count(*) FROM devices d WHERE d.folder_id = f.id)
	FROM device_folders f JOIN users u ON u.id = f.owner_id`

func scanFolder(row interface{ Scan(...any) error }) (*Folder, error) {
	f := &Folder{}
	var prio *int16
	if err := row.Scan(&f.ID, &f.OwnerID, &f.OwnerName, &f.Name, &f.Color, &prio, &f.SortOrder, &f.CreatedAt, &f.Devices); err != nil {
		return nil, mapErr(err)
	}
	f.Priority = prioFromDB(prio)
	return f, nil
}

// InsertFolder creates a folder (ErrConflict if the owner has one of that name).
func (s *Store) InsertFolder(ctx context.Context, f *Folder) error {
	return mapErr(s.pool.QueryRow(ctx, `INSERT INTO device_folders (id, owner_id, name, color, priority, sort_order)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING created_at`,
		f.ID, f.OwnerID, f.Name, f.Color, prioToDB(f.Priority), f.SortOrder).Scan(&f.CreatedAt))
}

// GetFolder by ID.
func (s *Store) GetFolder(ctx context.Context, id string) (*Folder, error) {
	return scanFolder(s.pool.QueryRow(ctx, folderSelect+` WHERE f.id=$1`, id))
}

// ListFolders returns the folders of a user (ownerID "" = all users) in
// display order.
func (s *Store) ListFolders(ctx context.Context, ownerID string) ([]*Folder, error) {
	q, args := folderSelect, []any{}
	if ownerID != "" {
		q += ` WHERE f.owner_id=$1`
		args = append(args, ownerID)
	}
	rows, err := s.pool.Query(ctx, q+` ORDER BY u.username, f.sort_order, lower(f.name)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Folder{}
	for rows.Next() {
		f, err := scanFolder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// UpdateFolder stores name, colour, default priority and sort order.
func (s *Store) UpdateFolder(ctx context.Context, f *Folder) error {
	tag, err := s.pool.Exec(ctx, `UPDATE device_folders SET name=$2, color=$3, priority=$4, sort_order=$5 WHERE id=$1`,
		f.ID, f.Name, f.Color, prioToDB(f.Priority), f.SortOrder)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteFolder deletes a folder; its devices become unfiled.
func (s *Store) DeleteFolder(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM device_folders WHERE id=$1`, id)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// OrgUpdate changes how a device is organised: folder, tags, priority.
type OrgUpdate struct {
	SetFolder bool
	FolderID  string // "" = unfile
	SetTags   bool
	Tags      []string
	// SetPriority with a nil Priority clears the device's own priority.
	SetPriority bool
	Priority    *model.Priority
}

// UpdateDeviceOrg applies an OrgUpdate (no spec change: the revision stays).
func (s *Store) UpdateDeviceOrg(ctx context.Context, id string, u OrgUpdate) error {
	d, err := s.GetDevice(ctx, id)
	if err != nil {
		return err
	}
	if u.SetFolder {
		d.FolderID = u.FolderID
	}
	if u.SetTags {
		d.Tags = u.Tags
	}
	if u.SetPriority {
		d.Priority = u.Priority
	}
	_, err = s.pool.Exec(ctx, `UPDATE devices SET folder_id=$2, tags=$3, priority=$4, updated_at=now() WHERE id=$1`,
		id, nullID(d.FolderID), nonNilStrings(d.Tags), prioToDB(d.Priority))
	return mapErr(err)
}

// StopPreempted turns a running device off because it was preempted. It
// returns false if the device isn't running (any more).
func (s *Store) StopPreempted(ctx context.Context, id, reason string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE devices SET power='stopped', power_changed_at=now(), preempted_at=now(), preempted_reason=$2,
		restart_pending=false, start_pending_since=NULL, start_waits_for='{}', revision=revision+1, updated_at=now()
		WHERE id=$1 AND power='running' AND NOT deleting`, id, reason)
	if err != nil {
		return false, mapErr(err)
	}
	return tag.RowsAffected() > 0, nil
}

// QueueStart marks a stopped device as starting as soon as the devices in
// waitsFor have stopped. Its power stays stopped until then.
func (s *Store) QueueStart(ctx context.Context, id string, waitsFor []string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE devices SET start_pending_since=now(), start_waits_for=$2::text[]::uuid[], updated_at=now()
		WHERE id=$1 AND power='stopped' AND NOT deleting`, id, nonNilStrings(waitsFor))
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CompleteStart turns a device with a pending start on. False if there is
// no pending start (it was cancelled, the device stopped or deleted).
func (s *Store) CompleteStart(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE devices SET power='running', power_changed_at=now(), preempted_at=NULL, preempted_reason='',
		start_pending_since=NULL, start_waits_for='{}', revision=revision+1, updated_at=now()
		WHERE id=$1 AND start_pending_since IS NOT NULL AND NOT deleting`, id)
	if err != nil {
		return false, mapErr(err)
	}
	return tag.RowsAffected() > 0, nil
}

// CancelStart drops a pending start (the device stays stopped).
func (s *Store) CancelStart(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE devices SET start_pending_since=NULL, start_waits_for='{}', updated_at=now()
		WHERE id=$1 AND start_pending_since IS NOT NULL`, id)
	if err != nil {
		return false, mapErr(err)
	}
	return tag.RowsAffected() > 0, nil
}

// ListPendingStarts returns the devices with a pending start.
func (s *Store) ListPendingStarts(ctx context.Context) ([]*Device, error) {
	return s.queryDevices(ctx, "WHERE d.start_pending_since IS NOT NULL AND NOT d.deleting")
}
