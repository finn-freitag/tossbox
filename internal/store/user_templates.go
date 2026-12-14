package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// User template states.
const (
	TemplateCapturing = "capturing"
	TemplateReady     = "ready"
	TemplateFailed    = "failed"
)

// UserTemplate row (a personal template made with "save as template").
type UserTemplate struct {
	ID                string
	OwnerID           string
	OwnerName         string // joined
	Name              string
	Description       string
	State             string
	Message           string
	Error             string
	Shared            bool
	ArtifactID        string
	BasedOnTemplateID string
	BasedOnVersion    string
	Driver            string
	Arch              string
	Backend           string
	Family            string
	Generalized       bool
	MinStorageGB      int64
	Template          json.RawMessage
	SourceDeviceID    string
	CaptureID         string
	CaptureBackupID   string
	CreatedAt         time.Time
	// Joined from the artifact.
	ArtifactState string
	SizeBytes     int64
	DoneBytes     int64
	TotalBytes    int64
	SHA256        string
	Info          json.RawMessage
}

const userTemplateSelect = `SELECT t.id, t.owner_id, coalesce(u.username, ''), t.name, t.description, t.state, t.message, t.error,
	t.shared, coalesce(t.artifact_id::text, ''), t.based_on_template_id, t.based_on_version, t.driver, t.arch, t.backend, t.family,
	t.generalized, t.min_storage_gb, t.template, coalesce(t.source_device_id::text, ''), coalesce(t.capture_id::text, ''),
	coalesce(t.capture_backup_id::text, ''), t.created_at,
	coalesce(a.state, ''), coalesce(a.size_bytes, 0), coalesce(a.done_bytes, 0), coalesce(a.total_bytes, 0), coalesce(a.sha256, ''), coalesce(a.info, '{}')
	FROM user_templates t LEFT JOIN users u ON u.id = t.owner_id LEFT JOIN artifacts a ON a.id = t.artifact_id`

func scanUserTemplate(row interface{ Scan(...any) error }) (*UserTemplate, error) {
	t := &UserTemplate{}
	err := row.Scan(&t.ID, &t.OwnerID, &t.OwnerName, &t.Name, &t.Description, &t.State, &t.Message, &t.Error,
		&t.Shared, &t.ArtifactID, &t.BasedOnTemplateID, &t.BasedOnVersion, &t.Driver, &t.Arch, &t.Backend, &t.Family,
		&t.Generalized, &t.MinStorageGB, &t.Template, &t.SourceDeviceID, &t.CaptureID,
		&t.CaptureBackupID, &t.CreatedAt,
		&t.ArtifactState, &t.SizeBytes, &t.DoneBytes, &t.TotalBytes, &t.SHA256, &t.Info)
	return t, mapErr(err)
}

func (s *Store) queryUserTemplates(ctx context.Context, where string, args ...any) ([]*UserTemplate, error) {
	rows, err := s.pool.Query(ctx, userTemplateSelect+" "+where+" ORDER BY t.created_at, t.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*UserTemplate{}
	for rows.Next() {
		t, err := scanUserTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// InsertUserTemplate creates a template with its (pending) image artifact
// and bumps the source device's revision (the capture goes into its spec).
func (s *Store) InsertUserTemplate(ctx context.Context, t *UserTemplate, a *Artifact) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE devices SET revision=revision+1, updated_at=now() WHERE id=$1 AND NOT deleting`, t.SourceDeviceID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if err := insertArtifact(ctx, tx, a); err != nil {
			return err
		}
		if t.Template == nil {
			t.Template = json.RawMessage(`{}`)
		}
		return tx.QueryRow(ctx, `INSERT INTO user_templates (id, owner_id, name, description, state, artifact_id, based_on_template_id,
			based_on_version, driver, arch, backend, family, generalized, min_storage_gb, template, source_device_id, capture_id, capture_backup_id)
			VALUES ($1,$2,$3,$4,'capturing',$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17) RETURNING created_at`,
			t.ID, t.OwnerID, t.Name, t.Description, a.ID, t.BasedOnTemplateID, t.BasedOnVersion, t.Driver, t.Arch, t.Backend,
			t.Family, t.Generalized, t.MinStorageGB, t.Template, t.SourceDeviceID, t.CaptureID, nullID(t.CaptureBackupID)).Scan(&t.CreatedAt)
	})
}

// GetUserTemplate by id.
func (s *Store) GetUserTemplate(ctx context.Context, id string) (*UserTemplate, error) {
	return scanUserTemplate(s.pool.QueryRow(ctx, userTemplateSelect+` WHERE t.id=$1`, id))
}

// ListUserTemplates returns the templates of a user plus shared ones
// (ownerID "" = all).
func (s *Store) ListUserTemplates(ctx context.Context, ownerID string, withShared bool) ([]*UserTemplate, error) {
	switch {
	case ownerID == "":
		return s.queryUserTemplates(ctx, "")
	case withShared:
		return s.queryUserTemplates(ctx, `WHERE t.owner_id=$1 OR (t.shared AND t.state='ready')`, ownerID)
	default:
		return s.queryUserTemplates(ctx, `WHERE t.owner_id=$1`, ownerID)
	}
}

// ListDeviceCaptures returns the templates being captured from a device.
func (s *Store) ListDeviceCaptures(ctx context.Context, deviceID string) ([]*UserTemplate, error) {
	return s.queryUserTemplates(ctx, `WHERE t.source_device_id=$1 AND t.state='capturing'`, deviceID)
}

// FinishUserTemplate ends a capture: ready (with the image's arch, backend
// and minimum disk size) or failed.
func (s *Store) FinishUserTemplate(ctx context.Context, id, state, errMsg, arch, backend string, minStorageGB int64) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE user_templates SET state=$2, error=$3, message='', arch=coalesce(nullif($4, ''), arch),
		backend=coalesce(nullif($5, ''), backend), min_storage_gb=greatest(min_storage_gb, $6)
		WHERE id=$1 AND state='capturing'`, id, state, errMsg, arch, backend, minStorageGB)
	if err != nil {
		return false, mapErr(err)
	}
	return tag.RowsAffected() > 0, nil
}

// SetUserTemplateMessage stores capture progress.
func (s *Store) SetUserTemplateMessage(ctx context.Context, id, msg string) error {
	_, err := s.pool.Exec(ctx, `UPDATE user_templates SET message=$2 WHERE id=$1 AND message IS DISTINCT FROM $2`, id, msg)
	return mapErr(err)
}

// UpdateUserTemplateMeta changes name, description and sharing.
func (s *Store) UpdateUserTemplateMeta(ctx context.Context, id, name, description string, shared bool) error {
	_, err := s.pool.Exec(ctx, `UPDATE user_templates SET name=$2, description=$3, shared=$4 WHERE id=$1`, id, name, description, shared)
	return mapErr(err)
}

// DeleteUserTemplate deletes the row (the artifact separately).
func (s *Store) DeleteUserTemplate(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM user_templates WHERE id=$1`, id)
	return mapErr(err)
}

// UserTemplateByArtifact returns the template of an image artifact.
func (s *Store) UserTemplateByArtifact(ctx context.Context, artifactID string) (*UserTemplate, error) {
	return scanUserTemplate(s.pool.QueryRow(ctx, userTemplateSelect+` WHERE t.artifact_id=$1`, artifactID))
}
