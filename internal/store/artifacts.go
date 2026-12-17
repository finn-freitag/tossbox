package store

import (
	"context"
	"encoding/json"
	"time"
)

// Artifact kinds, purposes and states.
const (
	ArtifactKindBackup = "backup"
	ArtifactKindImage  = "image"

	ArtifactPurposeBackup   = "backup"   // off-node backup of a device
	ArtifactPurposeMove     = "move"     // temporary, while moving a device
	ArtifactPurposeTemplate = "template" // image of a user template

	ArtifactPending = "pending"
	ArtifactReady   = "ready"
	ArtifactFailed  = "failed"
)

// Artifact row.
type Artifact struct {
	ID               string          `json:"id"`
	Kind             string          `json:"kind"`
	Purpose          string          `json:"purpose"`
	OwnerID          string          `json:"owner_id"`
	OwnerName        string          `json:"owner_name"` // joined
	State            string          `json:"state"`
	Message          string          `json:"message"`
	Error            string          `json:"error"`
	DoneBytes        int64           `json:"done_bytes"`
	TotalBytes       int64           `json:"total_bytes"`
	Driver           string          `json:"driver"`
	SourceDeviceID   string          `json:"source_device_id"`
	SourceDeviceName string          `json:"source_device_name"`
	SourceHostname   string          `json:"source_hostname"`
	SourceNodeID     string          `json:"source_node_id"`
	SourceBackupID   string          `json:"source_backup_id"`
	Source           json.RawMessage `json:"source"`
	Name             string          `json:"name"`
	SizeBytes        int64           `json:"size_bytes"`
	ContentSizeBytes int64           `json:"content_size_bytes"`
	SHA256           string          `json:"sha256"`
	Info             json.RawMessage `json:"info"`
	StorageBackend   string          `json:"storage_backend"`
	StorageKey       string          `json:"storage_key"`
	CreatedAt        time.Time       `json:"created_at"`
	CompletedAt      *time.Time      `json:"completed_at"`
	OrphanedAt       *time.Time      `json:"orphaned_at"`
	// DeviceExists: the source device still exists (joined).
	DeviceExists bool `json:"device_exists"`
}

const artifactSelect = `SELECT a.id, a.kind, a.purpose, a.owner_id, coalesce(u.username, ''), a.state, a.message, a.error,
	a.done_bytes, a.total_bytes, a.driver, coalesce(a.source_device_id::text, ''), a.source_device_name, a.source_hostname,
	coalesce(a.source_node_id::text, ''), coalesce(a.source_backup_id::text, ''), a.source, a.name, a.size_bytes,
	a.content_size_bytes, a.sha256, a.info, a.storage_backend, a.storage_key, a.created_at, a.completed_at, a.orphaned_at,
	EXISTS (SELECT 1 FROM devices d WHERE d.id = a.source_device_id)
	FROM artifacts a LEFT JOIN users u ON u.id = a.owner_id`

func scanArtifact(row interface{ Scan(...any) error }) (*Artifact, error) {
	a := &Artifact{}
	err := row.Scan(&a.ID, &a.Kind, &a.Purpose, &a.OwnerID, &a.OwnerName, &a.State, &a.Message, &a.Error,
		&a.DoneBytes, &a.TotalBytes, &a.Driver, &a.SourceDeviceID, &a.SourceDeviceName, &a.SourceHostname,
		&a.SourceNodeID, &a.SourceBackupID, &a.Source, &a.Name, &a.SizeBytes,
		&a.ContentSizeBytes, &a.SHA256, &a.Info, &a.StorageBackend, &a.StorageKey, &a.CreatedAt, &a.CompletedAt, &a.OrphanedAt,
		&a.DeviceExists)
	return a, mapErr(err)
}

func (s *Store) queryArtifacts(ctx context.Context, where string, args ...any) ([]*Artifact, error) {
	rows, err := s.pool.Query(ctx, artifactSelect+" "+where+" ORDER BY a.created_at, a.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Artifact{}
	for rows.Next() {
		a, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func nullID(id string) any {
	if id == "" {
		return nil
	}
	return id
}

// InsertArtifact creates an artifact row (state pending).
func (s *Store) InsertArtifact(ctx context.Context, a *Artifact) error {
	return insertArtifact(ctx, s.pool, a)
}

func insertArtifact(ctx context.Context, q queryer, a *Artifact) error {
	if a.Source == nil {
		a.Source = json.RawMessage(`{}`)
	}
	if a.State == "" {
		a.State = ArtifactPending
	}
	return mapErr(q.QueryRow(ctx, `INSERT INTO artifacts (id, kind, purpose, owner_id, state, driver, source_device_id, source_device_name,
		source_hostname, source_node_id, source_backup_id, source, name)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING created_at`,
		a.ID, a.Kind, a.Purpose, a.OwnerID, a.State, a.Driver, nullID(a.SourceDeviceID), a.SourceDeviceName,
		a.SourceHostname, nullID(a.SourceNodeID), nullID(a.SourceBackupID), a.Source, a.Name).Scan(&a.CreatedAt))
}

// GetArtifact by id.
func (s *Store) GetArtifact(ctx context.Context, id string) (*Artifact, error) {
	return scanArtifact(s.pool.QueryRow(ctx, artifactSelect+` WHERE a.id=$1`, id))
}

// ListArtifacts returns artifacts of a purpose (ownerID "" = all users).
func (s *Store) ListArtifacts(ctx context.Context, purpose, ownerID string) ([]*Artifact, error) {
	if ownerID == "" {
		return s.queryArtifacts(ctx, `WHERE a.purpose=$1`, purpose)
	}
	return s.queryArtifacts(ctx, `WHERE a.purpose=$1 AND a.owner_id=$2`, purpose, ownerID)
}

// ListDeviceArtifacts returns the artifacts taken from a device.
func (s *Store) ListDeviceArtifacts(ctx context.Context, deviceID string) ([]*Artifact, error) {
	return s.queryArtifacts(ctx, `WHERE a.source_device_id=$1`, deviceID)
}

// CompleteArtifact marks an artifact ready with its verified payload. It
// returns false if the artifact doesn't exist or already was complete.
func (s *Store) CompleteArtifact(ctx context.Context, id string, size, contentSize int64, sha256 string, info json.RawMessage, backend, key string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE artifacts SET state='ready', error='', message='', size_bytes=$2, content_size_bytes=$3,
		sha256=$4, info=$5, storage_backend=$6, storage_key=$7, done_bytes=$2, total_bytes=$2, completed_at=now()
		WHERE id=$1 AND state <> 'ready'`, id, size, contentSize, sha256, info, backend, key)
	if err != nil {
		return false, mapErr(err)
	}
	return tag.RowsAffected() > 0, nil
}

// ArtifactProgress is an agent-reported transfer state of an unfinished artifact.
type ArtifactProgress struct {
	State      string // pending or failed ("" = keep)
	Message    string
	Error      string
	DoneBytes  int64
	TotalBytes int64
}

// UpdateArtifactProgress stores progress of an artifact that isn't ready.
// It returns true if the state changed to failed.
func (s *Store) UpdateArtifactProgress(ctx context.Context, id string, p ArtifactProgress) (bool, error) {
	var old string
	err := s.pool.QueryRow(ctx, `UPDATE artifacts n SET state=coalesce(nullif($2, ''), n.state), message=$3, error=$4, done_bytes=$5, total_bytes=$6
		FROM artifacts o WHERE n.id=$1 AND o.id=n.id AND n.state <> 'ready'
		AND (n.state, n.message, n.error, n.done_bytes, n.total_bytes) IS DISTINCT FROM (coalesce(nullif($2, ''), n.state), $3, $4, $5, $6)
		RETURNING o.state`, id, p.State, p.Message, p.Error, p.DoneBytes, p.TotalBytes).Scan(&old)
	if err = mapErr(err); err == ErrNotFound {
		return false, nil
	}
	return err == nil && p.State == ArtifactFailed && old != ArtifactFailed, err
}

// ResetArtifact sets a failed or pending artifact back to pending (retry).
func (s *Store) ResetArtifact(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE artifacts SET state='pending', error='', message='', done_bytes=0, total_bytes=0 WHERE id=$1 AND state <> 'ready'`, id)
	return mapErr(err)
}

// FailArtifact marks an unfinished artifact failed.
func (s *Store) FailArtifact(ctx context.Context, id, msg string) error {
	_, err := s.pool.Exec(ctx, `UPDATE artifacts SET state='failed', error=$2 WHERE id=$1 AND state <> 'ready'`, id, msg)
	return mapErr(err)
}

// RenameArtifact changes the display name.
func (s *Store) RenameArtifact(ctx context.Context, id, name string) error {
	_, err := s.pool.Exec(ctx, `UPDATE artifacts SET name=$2 WHERE id=$1`, id, name)
	return mapErr(err)
}

// DeleteArtifactRow deletes an artifact row (its tokens cascade). The
// payload must be deleted from the storage separately.
func (s *Store) DeleteArtifactRow(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM artifacts WHERE id=$1`, id)
	return mapErr(err)
}

// OrphanDeviceArtifacts records that the device of its artifacts is gone.
func (s *Store) OrphanDeviceArtifacts(ctx context.Context, deviceID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE artifacts SET orphaned_at=now() WHERE source_device_id=$1 AND orphaned_at IS NULL`, deviceID)
	return mapErr(err)
}

// ListOrphanedBackupArtifacts returns off-node backups whose device was
// deleted before the given time.
func (s *Store) ListOrphanedBackupArtifacts(ctx context.Context, before time.Time) ([]*Artifact, error) {
	return s.queryArtifacts(ctx, `WHERE a.purpose='backup' AND a.orphaned_at IS NOT NULL AND a.orphaned_at < $1
		AND NOT EXISTS (SELECT 1 FROM devices d WHERE d.id = a.source_device_id)`, before)
}

// ArtifactUsageBytes is the storage a user's backups and templates use
// (ready plus the reported size of unfinished ones). Move artifacts are
// temporary and not counted.
func (s *Store) ArtifactUsageBytes(ctx context.Context, ownerID string) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `SELECT coalesce(sum(size_bytes), 0) FROM artifacts WHERE owner_id=$1 AND purpose <> 'move' AND state='ready'`, ownerID).Scan(&n)
	return n, err
}

// ArtifactReservedBytes is the declared size of a user's uploads in
// progress (not counting the artifact except), which they will occupy once
// done.
func (s *Store) ArtifactReservedBytes(ctx context.Context, ownerID, except string) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `SELECT coalesce(sum(total_bytes), 0) FROM artifacts
		WHERE owner_id=$1 AND purpose <> 'move' AND state='pending' AND id::text <> $2`, ownerID, except).Scan(&n)
	return n, err
}

// ArtifactToken row.
type ArtifactToken struct {
	ID         string
	Hash       string
	ArtifactID string
	NodeID     string
	DeviceID   string
	Direction  string // upload | download
	ExpiresAt  time.Time
	CreatedAt  time.Time
}

const tokenCols = `id, token_hash, artifact_id, node_id, device_id, direction, expires_at, created_at`

func scanToken(row interface{ Scan(...any) error }) (*ArtifactToken, error) {
	t := &ArtifactToken{}
	err := row.Scan(&t.ID, &t.Hash, &t.ArtifactID, &t.NodeID, &t.DeviceID, &t.Direction, &t.ExpiresAt, &t.CreatedAt)
	return t, mapErr(err)
}

// InsertArtifactToken stores a token (hash only).
func (s *Store) InsertArtifactToken(ctx context.Context, t *ArtifactToken) error {
	return mapErr(s.pool.QueryRow(ctx, `INSERT INTO artifact_tokens (id, token_hash, artifact_id, node_id, device_id, direction, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING created_at`,
		t.ID, t.Hash, t.ArtifactID, t.NodeID, t.DeviceID, t.Direction, t.ExpiresAt).Scan(&t.CreatedAt))
}

// GetArtifactToken by id.
func (s *Store) GetArtifactToken(ctx context.Context, id string) (*ArtifactToken, error) {
	return scanToken(s.pool.QueryRow(ctx, `SELECT `+tokenCols+` FROM artifact_tokens WHERE id=$1`, id))
}

// LatestArtifactToken returns the newest token for a transfer.
func (s *Store) LatestArtifactToken(ctx context.Context, artifactID, nodeID, deviceID, direction string) (*ArtifactToken, error) {
	return scanToken(s.pool.QueryRow(ctx, `SELECT `+tokenCols+` FROM artifact_tokens
		WHERE artifact_id=$1 AND node_id=$2 AND device_id=$3 AND direction=$4 ORDER BY created_at DESC, id LIMIT 1`,
		artifactID, nodeID, deviceID, direction))
}

// RevokeArtifactTokens deletes all tokens of a transfer.
func (s *Store) RevokeArtifactTokens(ctx context.Context, artifactID, nodeID, deviceID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM artifact_tokens WHERE artifact_id=$1 AND node_id=$2 AND device_id=$3`, artifactID, nodeID, deviceID)
	return mapErr(err)
}

// RevokeDeviceArtifactTokens deletes all tokens issued for a device, on
// one node ("" = all nodes).
func (s *Store) RevokeDeviceArtifactTokens(ctx context.Context, deviceID, nodeID string) error {
	if nodeID == "" {
		_, err := s.pool.Exec(ctx, `DELETE FROM artifact_tokens WHERE device_id=$1`, deviceID)
		return mapErr(err)
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM artifact_tokens WHERE device_id=$1 AND node_id=$2`, deviceID, nodeID)
	return mapErr(err)
}

// RevokeNodeArtifactTokens deletes all tokens of a node (certificate revoked).
func (s *Store) RevokeNodeArtifactTokens(ctx context.Context, nodeID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM artifact_tokens WHERE node_id=$1`, nodeID)
	return mapErr(err)
}

// DevicesWithExpiringTokens returns (device, node) pairs whose newest token
// of some transfer is still valid but expires before the given time.
func (s *Store) DevicesWithExpiringTokens(ctx context.Context, before time.Time) ([][2]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT t.device_id::text, t.node_id::text FROM artifact_tokens t
		WHERE t.expires_at > now() AND t.expires_at < $1 AND NOT EXISTS (
			SELECT 1 FROM artifact_tokens n WHERE n.artifact_id=t.artifact_id AND n.node_id=t.node_id
			AND n.device_id=t.device_id AND n.direction=t.direction AND n.created_at > t.created_at)`, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var d, n string
		if err := rows.Scan(&d, &n); err != nil {
			return nil, err
		}
		out = append(out, [2]string{d, n})
	}
	return out, rows.Err()
}

// PurgeArtifactTokens deletes tokens that expired before the given time.
func (s *Store) PurgeArtifactTokens(ctx context.Context, before time.Time) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM artifact_tokens WHERE expires_at < $1`, before)
	return mapErr(err)
}

// ArtifactRestoreInUse reports whether a device is still being restored
// from the artifact (or created from it as a template image).
func (s *Store) ArtifactRestoreInUse(ctx context.Context, id string) (bool, error) {
	var b bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM devices WHERE NOT deleting AND (
		(restore_artifact_id=$1 AND restore_revision <> restore_applied_revision)
		OR (template_spec->'image'->>'url' = 'artifact:' || $1::text AND state IN ('pending', 'provisioning'))))`, id).Scan(&b)
	return b, err
}
