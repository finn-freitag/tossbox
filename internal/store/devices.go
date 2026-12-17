package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/jackc/pgx/v5"
)

// Service row (one exposed service of a device).
type Service struct {
	Name         string
	InternalPort int
	PublicPort   int
}

// Device row.
type Device struct {
	ID             string
	OwnerID        string
	OwnerName      string // joined
	NodeID         string // "" if unassigned
	Driver         string
	TemplateID     string
	TemplateName   string
	TemplateFamily string
	TemplateSpec   json.RawMessage
	Name           string
	Hostname       string
	Res            model.Resources
	Power          string
	State          string
	Ready          bool
	StatusMessage  string
	InternalIP     string
	StorageUsedMB  int64
	MemoryUsedMB   int64
	CPUUsedPercent float64
	UsageAt        *time.Time
	Exposure       string
	Allowlist      []string
	LicenseMode    string
	LicensePool    string // from license_leases
	LicenseKeyEnc  string
	Username       string
	PasswordEnc    string
	SSHKeys        []string
	ADBKeys        []string
	NetworkPolicy  string
	GPU            bool
	Params         map[string]string
	TTLHours       int
	ExpiresAt      *time.Time
	Revision       int64
	// Password reset: wanted revision, revision active in the device, error.
	PasswordRevision        int64
	PasswordAppliedRevision int64
	PasswordError           string
	// Restore: wanted revision and backup, revision the node applied, error.
	RestoreRevision        int64
	RestoreBackupID        string
	RestoreAppliedRevision int64
	RestoreError           string
	// Backup schedule (BackupIntervalHours 0 = off).
	BackupIntervalHours int
	BackupKeep          int
	BackupNextAt        *time.Time
	Backups             []Backup // oldest first
	// BackupExport: scheduled backups are exported off the node too.
	BackupExport bool
	// RestoreArtifactID: the restore request is from this artifact (not a local backup).
	RestoreArtifactID string
	// Resize: what the node reports the device has (nil = unknown), whether
	// Res waits for the next stop, why it isn't applied.
	AppliedRes       *model.Resources
	ResourcesPending bool
	ResizeError      string
	// RestartPending: stop and start the device again (apply a resize now).
	RestartPending bool
	// Folder (FolderID "" = none) with the folder's name, colour and
	// default priority, joined.
	FolderID       string
	FolderName     string
	FolderColor    string
	FolderPriority *model.Priority
	Tags           []string
	// Priority is the device's own priority (nil = the folder's default).
	Priority *model.Priority
	// PowerChangedAt: when the desired power state last changed.
	PowerChangedAt time.Time
	// Preempted: the device was stopped to make room for another one.
	PreemptedAt     *time.Time
	PreemptedReason string
	// StartPendingSince: a start waits for the devices in StartWaitsFor
	// (stopped by preemption) to stop. The device counts as running for
	// capacity while Power is still stopped.
	StartPendingSince *time.Time
	StartWaitsFor     []string
	Deleting          bool
	CreatedAt         time.Time
	UpdatedAt         time.Time
	Services          []Service
}

// Service returns the named service or nil.
func (d *Device) Service(name string) *Service {
	for i := range d.Services {
		if d.Services[i].Name == name {
			return &d.Services[i]
		}
	}
	return nil
}

const deviceSelect = `SELECT d.id, d.owner_id, u.username, coalesce(d.node_id::text, ''), d.driver, d.template_id, d.template_name,
	d.template_family, d.template_spec, d.name, d.hostname, d.vcpus, d.cpu_cap_percent, d.ram_mb, d.storage_gb, d.power,
	d.state, d.ready, d.status_message, d.internal_ip, d.storage_used_mb, d.exposure, d.allowlist, d.license_mode,
	coalesce(l.pool, ''), d.license_key_enc, d.username, d.password_enc, d.ssh_keys, d.params, d.ttl_hours, d.expires_at,
	d.revision, d.deleting, d.created_at, d.updated_at, d.adb_keys, d.network_policy, d.gpu, d.memory_used_mb, d.cpu_used_percent, d.usage_at,
	d.password_revision, d.password_applied_revision, d.password_error,
	d.restore_revision, d.restore_backup_id, d.restore_applied_revision, d.restore_error,
	d.backup_interval_hours, d.backup_keep, d.backup_next_at,
	coalesce((SELECT json_agg(json_build_object('id', b.id, 'name', b.name, 'scheduled', b.scheduled, 'state', b.state,
	          'message', b.message, 'error', b.error, 'size_mb', b.size_mb, 'created_at', b.created_at, 'captured_at', b.captured_at,
	          'node_id', coalesce(b.node_id::text, ''), 'internal', b.internal,
	          'export', (SELECT json_build_object('artifact_id', a.id, 'state', a.state, 'message', a.message, 'error', a.error,
	                     'done_bytes', a.done_bytes, 'total_bytes', a.total_bytes, 'size_bytes', a.size_bytes)
	                     FROM artifacts a WHERE a.id = b.artifact_id))
	          ORDER BY b.created_at, b.id) FROM device_backups b WHERE b.device_id = d.id), '[]'),
	coalesce((SELECT json_agg(json_build_array(s.name, s.internal_port, s.public_port) ORDER BY s.public_port)
	          FROM device_services s WHERE s.device_id = d.id), '[]'),
	d.backup_export, coalesce(d.restore_artifact_id::text, ''), d.applied_resources, d.resources_pending, d.resize_error, d.restart_pending,
	coalesce(d.folder_id::text, ''), coalesce(f.name, ''), coalesce(f.color, ''), f.priority, d.tags, d.priority,
	d.power_changed_at, d.preempted_at, d.preempted_reason, d.start_pending_since, d.start_waits_for::text[]
	FROM devices d JOIN users u ON u.id = d.owner_id LEFT JOIN license_leases l ON l.device_id = d.id
	LEFT JOIN device_folders f ON f.id = d.folder_id`

func scanDevice(row interface{ Scan(...any) error }) (*Device, error) {
	d := &Device{}
	var svcs [][]any
	var folderPrio, prio *int16
	err := row.Scan(&d.ID, &d.OwnerID, &d.OwnerName, &d.NodeID, &d.Driver, &d.TemplateID, &d.TemplateName,
		&d.TemplateFamily, &d.TemplateSpec, &d.Name, &d.Hostname, &d.Res.VCPUs, &d.Res.CPUCapPercent, &d.Res.RAMMB, &d.Res.StorageGB, &d.Power,
		&d.State, &d.Ready, &d.StatusMessage, &d.InternalIP, &d.StorageUsedMB, &d.Exposure, &d.Allowlist, &d.LicenseMode,
		&d.LicensePool, &d.LicenseKeyEnc, &d.Username, &d.PasswordEnc, &d.SSHKeys, &d.Params, &d.TTLHours, &d.ExpiresAt,
		&d.Revision, &d.Deleting, &d.CreatedAt, &d.UpdatedAt, &d.ADBKeys, &d.NetworkPolicy, &d.GPU, &d.MemoryUsedMB, &d.CPUUsedPercent, &d.UsageAt,
		&d.PasswordRevision, &d.PasswordAppliedRevision, &d.PasswordError,
		&d.RestoreRevision, &d.RestoreBackupID, &d.RestoreAppliedRevision, &d.RestoreError,
		&d.BackupIntervalHours, &d.BackupKeep, &d.BackupNextAt, &d.Backups, &svcs,
		&d.BackupExport, &d.RestoreArtifactID, &d.AppliedRes, &d.ResourcesPending, &d.ResizeError, &d.RestartPending,
		&d.FolderID, &d.FolderName, &d.FolderColor, &folderPrio, &d.Tags, &prio,
		&d.PowerChangedAt, &d.PreemptedAt, &d.PreemptedReason, &d.StartPendingSince, &d.StartWaitsFor)
	if err != nil {
		return nil, mapErr(err)
	}
	d.FolderPriority, d.Priority = prioFromDB(folderPrio), prioFromDB(prio)
	if d.Tags == nil {
		d.Tags = []string{}
	}
	for _, s := range svcs {
		if len(s) != 3 {
			continue
		}
		name, _ := s[0].(string)
		ip, _ := s[1].(float64)
		pp, _ := s[2].(float64)
		d.Services = append(d.Services, Service{Name: name, InternalPort: int(ip), PublicPort: int(pp)})
	}
	if d.Allowlist == nil {
		d.Allowlist = []string{}
	}
	if d.Params == nil {
		d.Params = map[string]string{}
	}
	return d, nil
}

func prioFromDB(v *int16) *model.Priority {
	if v == nil {
		return nil
	}
	p := model.Priority(*v)
	return &p
}

func prioToDB(p *model.Priority) *int16 {
	if p == nil {
		return nil
	}
	v := int16(*p)
	return &v
}

// EffectivePriority is the device's own priority, else its folder's, else normal.
func (d *Device) EffectivePriority() model.Priority {
	return model.ResolvePriority(d.Priority, d.FolderPriority)
}

// Reserving reports whether the device counts as running for a node's RAM
// and CPU: it is on, being restarted, or waits for room to start.
func (d *Device) Reserving() bool {
	return d.Power == model.PowerRunning || d.RestartPending || d.StartPendingSince != nil
}

func (s *Store) queryDevices(ctx context.Context, where string, args ...any) ([]*Device, error) {
	rows, err := s.pool.Query(ctx, deviceSelect+" "+where+" ORDER BY d.created_at", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetDevice by ID.
func (s *Store) GetDevice(ctx context.Context, id string) (*Device, error) {
	return scanDevice(s.pool.QueryRow(ctx, deviceSelect+` WHERE d.id=$1`, id))
}

// ListDevices returns all devices (ownerID "" = all users).
func (s *Store) ListDevices(ctx context.Context, ownerID string) ([]*Device, error) {
	if ownerID == "" {
		return s.queryDevices(ctx, "")
	}
	return s.queryDevices(ctx, "WHERE d.owner_id=$1", ownerID)
}

// ListNodeDevices returns all devices assigned to a node.
func (s *Store) ListNodeDevices(ctx context.Context, nodeID string) ([]*Device, error) {
	return s.queryDevices(ctx, "WHERE d.node_id=$1", nodeID)
}

// ListExpiredDevices returns devices whose TTL has passed and that are not being deleted.
func (s *Store) ListExpiredDevices(ctx context.Context, now time.Time) ([]*Device, error) {
	return s.queryDevices(ctx, "WHERE d.expires_at IS NOT NULL AND d.expires_at < $1 AND NOT d.deleting", now)
}

// UsedPorts returns all allocated public ports.
func (s *Store) UsedPorts(ctx context.Context) (map[int]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT public_port FROM device_services`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	used := map[int]bool{}
	for rows.Next() {
		var p int
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		used[p] = true
	}
	return used, rows.Err()
}

// HostnameTaken reports whether a hostname is in use.
func (s *Store) HostnameTaken(ctx context.Context, h string) (bool, error) {
	var b bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM devices WHERE hostname=$1)`, h).Scan(&b)
	return b, err
}

// InsertDevice inserts a device with its services and license lease in one transaction.
func (s *Store) InsertDevice(ctx context.Context, d *Device) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var node any
		if d.NodeID != "" {
			node = d.NodeID
		}
		if d.Allowlist == nil {
			d.Allowlist = []string{}
		}
		if d.SSHKeys == nil {
			d.SSHKeys = []string{}
		}
		if d.ADBKeys == nil {
			d.ADBKeys = []string{}
		}
		if d.NetworkPolicy == "" {
			d.NetworkPolicy = "internet"
		}
		if d.Params == nil {
			d.Params = map[string]string{}
		}
		d.Tags = nonNilStrings(d.Tags)
		err := tx.QueryRow(ctx, `INSERT INTO devices (id, owner_id, node_id, driver, template_id, template_name, template_family,
			template_spec, name, hostname, vcpus, cpu_cap_percent, ram_mb, storage_gb, power, state, status_message, exposure, allowlist,
			license_mode, license_key_enc, username, password_enc, ssh_keys, params, ttl_hours, expires_at, revision, adb_keys, network_policy, gpu,
			restore_revision, restore_artifact_id, password_revision, folder_id, tags, priority, start_pending_since, start_waits_for)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31,$32,$33,$34,
			$35,$36,$37,$38,$39::text[]::uuid[])
			RETURNING created_at, updated_at`,
			d.ID, d.OwnerID, node, d.Driver, d.TemplateID, d.TemplateName, d.TemplateFamily, d.TemplateSpec, d.Name, d.Hostname,
			d.Res.VCPUs, d.Res.CPUCapPercent, d.Res.RAMMB, d.Res.StorageGB, d.Power, d.State, d.StatusMessage, d.Exposure, d.Allowlist,
			d.LicenseMode, d.LicenseKeyEnc, d.Username, d.PasswordEnc, d.SSHKeys, d.Params, d.TTLHours, d.ExpiresAt, d.Revision, d.ADBKeys, d.NetworkPolicy, d.GPU,
			d.RestoreRevision, nullID(d.RestoreArtifactID), d.PasswordRevision,
			nullID(d.FolderID), d.Tags, prioToDB(d.Priority), d.StartPendingSince, nonNilStrings(d.StartWaitsFor),
		).Scan(&d.CreatedAt, &d.UpdatedAt)
		if err != nil {
			return mapErr(err)
		}
		for _, svc := range d.Services {
			if _, err := tx.Exec(ctx, `INSERT INTO device_services (device_id, name, internal_port, public_port) VALUES ($1,$2,$3,$4)`,
				d.ID, svc.Name, svc.InternalPort, svc.PublicPort); err != nil {
				return mapErr(err)
			}
		}
		if d.LicensePool != "" && d.NodeID != "" {
			if _, err := tx.Exec(ctx, `INSERT INTO license_leases (device_id, node_id, pool) VALUES ($1,$2,$3)`, d.ID, d.NodeID, d.LicensePool); err != nil {
				return mapErr(err)
			}
		}
		return nil
	})
}

// DeviceStatus is the actual-state part of a device reported by the agent.
type DeviceStatus struct {
	State          string
	Ready          bool
	Message        string
	InternalIP     string
	StorageUsedMB  int64
	MemoryUsedMB   int64
	CPUUsedPercent float64
	// PasswordRevision is the password revision active in the device.
	PasswordRevision int64
	PasswordError    string
	// RestoreRevision is the last restore revision the node applied.
	RestoreRevision int64
	RestoreError    string
	// Resize state (AppliedRes nil = not reported).
	AppliedRes       *model.Resources
	ResourcesPending bool
	ResizeError      string
}

// UpdateDeviceStatus stores the agent-reported status. It returns false if
// the device doesn't exist (any more).
func (s *Store) UpdateDeviceStatus(ctx context.Context, id string, st DeviceStatus) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE devices SET state=$2, ready=$3, status_message=$4, internal_ip=$5, storage_used_mb=$6,
		memory_used_mb=$7, cpu_used_percent=$8, usage_at=now(), password_applied_revision=$9, password_error=$10,
		restore_applied_revision=$11, restore_error=$12, applied_resources=coalesce($13, applied_resources), resources_pending=$14,
		resize_error=$15, updated_at=now() WHERE id=$1`,
		id, st.State, st.Ready, st.Message, st.InternalIP, st.StorageUsedMB, st.MemoryUsedMB, st.CPUUsedPercent, st.PasswordRevision, st.PasswordError,
		st.RestoreRevision, st.RestoreError, st.AppliedRes, st.ResourcesPending, st.ResizeError)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// DeviceUpdate holds optional user-editable fields.
type DeviceUpdate struct {
	Name      *string
	Power     *string
	TTLHours  *int
	ExpiresAt **time.Time
	Allowlist *[]string
}

// UpdateDevice applies a DeviceUpdate and bumps the revision.
func (s *Store) UpdateDevice(ctx context.Context, id string, u DeviceUpdate) error {
	d, err := s.GetDevice(ctx, id)
	if err != nil {
		return err
	}
	if u.Name != nil {
		d.Name = *u.Name
	}
	powerChanged := u.Power != nil && *u.Power != d.Power
	if u.Power != nil {
		d.Power = *u.Power
	}
	if u.TTLHours != nil {
		d.TTLHours = *u.TTLHours
	}
	if u.ExpiresAt != nil {
		d.ExpiresAt = *u.ExpiresAt
	}
	if u.Allowlist != nil {
		d.Allowlist = *u.Allowlist
	}
	// A manual power change ends a pending restart (resize).
	_, err = s.pool.Exec(ctx, `UPDATE devices SET name=$2, power=$3, ttl_hours=$4, expires_at=$5, allowlist=$6,
		restart_pending = restart_pending AND power = $3,
		power_changed_at = CASE WHEN $7 THEN now() ELSE power_changed_at END,
		preempted_at = CASE WHEN $7 THEN NULL ELSE preempted_at END,
		preempted_reason = CASE WHEN $7 THEN '' ELSE preempted_reason END,
		start_pending_since = CASE WHEN $7 THEN NULL ELSE start_pending_since END,
		start_waits_for = CASE WHEN $7 THEN '{}' ELSE start_waits_for END,
		revision=revision+1, updated_at=now() WHERE id=$1`, id, d.Name, d.Power, d.TTLHours, d.ExpiresAt, d.Allowlist, powerChanged)
	return mapErr(err)
}

// ResetPassword stores a new (encrypted) device password and bumps the
// password revision and the spec revision.
func (s *Store) ResetPassword(ctx context.Context, id, passwordEnc string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE devices SET password_enc=$2, password_revision=password_revision+1, password_error='',
		revision=revision+1, updated_at=now() WHERE id=$1 AND NOT deleting`, id, passwordEnc)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkDeleting flags a device for deletion.
func (s *Store) MarkDeleting(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE devices SET deleting=true, state='destroying', status_message='Destroying', revision=revision+1, updated_at=now() WHERE id=$1`, id)
	return mapErr(err)
}

// DeleteDevice removes a device row (services and lease cascade, freeing ports).
func (s *Store) DeleteDevice(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM devices WHERE id=$1`, id)
	return mapErr(err)
}

// UpdateResources stores new requested resources (resize) and bumps the
// revision. With restart set, the device is stopped now and started again
// by the dashboard once it is stopped (restart_pending).
func (s *Store) UpdateResources(ctx context.Context, id string, r model.Resources, restart bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE devices SET vcpus=$2, ram_mb=$3, storage_gb=$4, cpu_cap_percent=$5,
		restart_pending = restart_pending OR $6, power = CASE WHEN $6 THEN 'stopped' ELSE power END,
		revision=revision+1, updated_at=now() WHERE id=$1 AND NOT deleting`, id, r.VCPUs, r.RAMMB, r.StorageGB, r.CPUCapPercent, restart)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func nonNilStrings(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// FinishRestart starts a device that was stopped for a restart.
func (s *Store) FinishRestart(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE devices SET restart_pending=false, power='running', revision=revision+1, updated_at=now()
		WHERE id=$1 AND restart_pending AND NOT deleting`, id)
	if err != nil {
		return false, mapErr(err)
	}
	return tag.RowsAffected() > 0, nil
}
