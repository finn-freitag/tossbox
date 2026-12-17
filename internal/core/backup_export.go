package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"github.com/google/uuid"

	"github.com/finn-freitag/tossbox/internal/catalog"
	"github.com/finn-freitag/tossbox/internal/events"
	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/store"
)

// deviceSource is stored with every backup artifact: what is needed to
// create a new device from it after the original is gone.
type deviceSource struct {
	TemplateID     string            `json:"template_id"`
	TemplateName   string            `json:"template_name"`
	TemplateFamily string            `json:"template_family"`
	TemplateSpec   json.RawMessage   `json:"template_spec"`
	Username       string            `json:"username"`
	PasswordEnc    string            `json:"password_enc"`
	Services       []string          `json:"services"`
	ServicePorts   map[string]int    `json:"service_ports"`
	Resources      model.Resources   `json:"resources"`
	Arch           string            `json:"arch"`
	Params         map[string]string `json:"params"`
	NetworkPolicy  string            `json:"network_policy"`
}

// backupArtifact builds the artifact row for an off-node copy of a backup.
func (s *Service) backupArtifact(d *store.Device, backupID, name, purpose string) *store.Artifact {
	src := deviceSource{
		TemplateID: d.TemplateID, TemplateName: d.TemplateName, TemplateFamily: d.TemplateFamily, TemplateSpec: d.TemplateSpec,
		Username: d.Username, PasswordEnc: d.PasswordEnc, Resources: d.Res, Params: d.Params, NetworkPolicy: d.NetworkPolicy,
		ServicePorts: map[string]int{},
	}
	for _, svc := range d.Services {
		src.Services = append(src.Services, svc.Name)
		src.ServicePorts[svc.Name] = svc.InternalPort
	}
	if n, err := s.store.GetNode(context.Background(), d.NodeID); err == nil {
		src.Arch = parseCaps(n.Capabilities).Arch
	}
	raw, _ := json.Marshal(src)
	if name == "" {
		name = d.Name
	}
	return &store.Artifact{
		ID: uuid.NewString(), Kind: store.ArtifactKindBackup, Purpose: purpose, OwnerID: d.OwnerID, Driver: d.Driver,
		SourceDeviceID: d.ID, SourceDeviceName: d.Name, SourceHostname: d.Hostname, SourceNodeID: d.NodeID,
		SourceBackupID: backupID, Source: raw, Name: name,
	}
}

// exportSupported reports whether the device's driver on its node can
// export backups.
func (s *Service) exportSupported(ctx context.Context, d *store.Device) bool {
	if d.NodeID == "" || s.blobs == nil {
		return false
	}
	n, err := s.store.GetNode(ctx, d.NodeID)
	if err != nil {
		return false
	}
	return driverInfo(parseCaps(n.Capabilities), d.Driver).BackupArtifacts
}

// exportFor decides whether a backup is exported: the user's choice (nil =
// the admin default), forced by the admin, possible on this node.
func (s *Service) exportFor(ctx context.Context, d *store.Device, want *bool) (bool, error) {
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return false, err
	}
	supported := s.exportSupported(ctx, d)
	switch {
	case st.BackupExport == model.BackupExportForced:
		if want != nil && !*want {
			return false, model.Errf(model.CodeForbidden, "the administrator requires backups to be stored off the node")
		}
		return supported, nil
	case want == nil:
		return supported && st.BackupExport == model.BackupExportDefault, nil
	case *want && !supported:
		if s.blobs == nil {
			return false, model.Errf(model.CodeConflict, "off-node storage is not configured on this dashboard")
		}
		return false, model.Errf(model.CodeConflict, "the %s driver on this device's node can't store backups off the node (it needs a newer tb-agent)", d.Driver)
	}
	return *want, nil
}

// ExportBackup stores an existing ready backup off the node, or retries a
// failed export (with a fresh upload token).
func (s *Service) ExportBackup(ctx context.Context, p Principal, id, backupID string) (*DeviceView, error) {
	d, err := s.backupTarget(ctx, p, id)
	if err != nil {
		return nil, err
	}
	b := d.Backup(backupID)
	if b == nil || b.Internal || (b.NodeID != "" && b.NodeID != d.NodeID) {
		return nil, model.Errf(model.CodeNotFound, "backup not found")
	}
	if !s.exportSupported(ctx, d) {
		return nil, model.Errf(model.CodeConflict, "the %s driver on this device's node can't store backups off the node", d.Driver)
	}
	if b.State == store.BackupFailed {
		return nil, model.Errf(model.CodeConflict, "the backup failed; create a new one")
	}
	switch {
	case b.Export == nil:
		owner, err := s.store.GetUser(ctx, d.OwnerID)
		if err != nil {
			return nil, err
		}
		if err := s.checkArtifactQuota(ctx, owner); err != nil {
			return nil, err
		}
		if err := s.store.SetBackupExport(ctx, d.ID, b.ID, s.backupArtifact(d, b.ID, b.Name, store.ArtifactPurposeBackup)); err != nil {
			return nil, notFoundAsDeleting(err)
		}
	case b.Export.State == store.ArtifactFailed:
		// A different upload token is how the agent is asked to retry.
		if err := s.store.ResetArtifact(ctx, b.Export.ArtifactID); err != nil {
			return nil, err
		}
		if err := s.store.RevokeArtifactTokens(ctx, b.Export.ArtifactID, d.NodeID, d.ID); err != nil {
			return nil, err
		}
		if err := s.store.BumpRevision(ctx, d.ID); err != nil {
			return nil, err
		}
	case b.Export.State == store.ArtifactReady:
		return nil, model.Errf(model.CodeConflict, "the backup is already stored off the node")
	default:
		return nil, model.Errf(model.CodeConflict, "the backup is already being stored off the node")
	}
	s.store.Audit(ctx, p.User.ID, "device.backup_export", d.ID, map[string]any{"hostname": d.Hostname, "backup": b.ID})
	return s.afterBackupChange(ctx, d.ID)
}

// applyBackupReports handles node-reported backups beyond their state:
// export progress and failures (hooks).
func (s *Service) applyBackupReports(ctx context.Context, d *store.Device, in []*agentv1.BackupStatus) (pruned bool) {
	turnedReady := false
	defer func() {
		// A scheduled backup finished: now the older ones may rotate out
		// (the node must be told to drop them).
		if turnedReady {
			if d2, err := s.store.GetDevice(ctx, d.ID); err == nil {
				n, err := s.pruneScheduled(ctx, d2)
				if err != nil {
					s.log.Warn("prune scheduled backups", "device", d.ID, "err", err)
				}
				pruned = n > 0
			}
		}
	}()
	for _, bs := range in {
		old := d.Backup(bs.GetBackupId())
		if old == nil {
			continue
		}
		if bs.GetState() == agentv1.BackupState_BACKUP_STATE_READY && old.State != store.BackupReady && old.Scheduled {
			turnedReady = true
		}
		if bs.GetState() == agentv1.BackupState_BACKUP_STATE_FAILED && old.State != store.BackupFailed && !old.Internal {
			s.events.BackupFailed(s.deviceAudience(ctx, d, RoleManager), events.Failure{DeviceID: d.ID, DeviceName: d.Name, ID: old.ID, Error: bs.GetError()})
		}
		ex := bs.GetExport()
		if ex == nil || old.Export == nil || ex.GetArtifactId() != old.Export.ArtifactID {
			continue
		}
		p := store.ArtifactProgress{Message: ex.GetMessage(), DoneBytes: ex.GetDoneBytes(), TotalBytes: ex.GetTotalBytes()}
		switch ex.GetState() {
		case agentv1.ExportState_EXPORT_STATE_FAILED:
			p.State, p.Error = store.ArtifactFailed, ex.GetError()
			if p.Error == "" {
				p.Error = "export failed"
			}
		case agentv1.ExportState_EXPORT_STATE_DONE:
			continue // the dashboard's own commit is authoritative
		}
		failed, err := s.store.UpdateArtifactProgress(ctx, old.Export.ArtifactID, p)
		if err != nil {
			s.log.Warn("export progress", "device", d.ID, "err", err)
		}
		if failed && !old.Internal {
			s.events.ExportFailed(s.deviceAudience(ctx, d, RoleManager), events.Failure{DeviceID: d.ID, DeviceName: d.Name, ID: old.Export.ArtifactID, Error: p.Error})
		}
		if failed && old.Internal {
			s.moveExportFailed(ctx, d.ID, old.Export.ArtifactID, p.Error)
		}
	}
	return false
}

// ---------------------------------------------------------------- off-node backups API

// OffNodeBackupView is an off-node backup ("My backups").
type OffNodeBackupView struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Owner OwnerRef `json:"owner"`
	// State: pending (being uploaded), ready, failed.
	State      string `json:"state"`
	Message    string `json:"message,omitempty"`
	Error      string `json:"error,omitempty"`
	DoneBytes  int64  `json:"done_bytes"`
	TotalBytes int64  `json:"total_bytes"`
	SizeBytes  int64  `json:"size_bytes"`
	// ContentSizeBytes: after decompression (0 = unknown).
	ContentSizeBytes int64  `json:"content_size_bytes"`
	SHA256           string `json:"sha256"`
	Compression      string `json:"compression"`
	Driver           string `json:"driver"`
	Backend          string `json:"backend,omitempty"`
	Arch             string `json:"arch"`
	Device           struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Hostname string `json:"hostname"`
		// Exists: the device hasn't been deleted.
		Exists bool `json:"exists"`
	} `json:"device"`
	Template     TemplateRef     `json:"template"`
	Resources    model.Resources `json:"resources"`
	MinStorageGB int64           `json:"min_storage_gb"`
	CreatedAt    time.Time       `json:"created_at"`
	CompletedAt  *time.Time      `json:"completed_at"`
	// CapturedAt: when the device state was captured.
	CapturedAt *time.Time `json:"captured_at"`
	// ExpiresAt: deleted then (orphan retention), nil = kept.
	ExpiresAt *time.Time `json:"expires_at"`
}

func (s *Service) offNodeView(a *store.Artifact, st model.Settings) *OffNodeBackupView {
	var src deviceSource
	_ = json.Unmarshal(a.Source, &src)
	info := parseInfo(a.Info)
	v := &OffNodeBackupView{
		ID: a.ID, Name: a.Name, Owner: OwnerRef{ID: a.OwnerID, Username: a.OwnerName}, State: a.State, Message: a.Message, Error: a.Error,
		DoneBytes: a.DoneBytes, TotalBytes: a.TotalBytes, SizeBytes: a.SizeBytes, ContentSizeBytes: a.ContentSizeBytes, SHA256: a.SHA256,
		Compression: info.GetCompression(), Driver: a.Driver, Backend: info.GetBackend(), Arch: src.Arch,
		Template:  TemplateRef{ID: src.TemplateID, Name: src.TemplateName, Family: src.TemplateFamily},
		Resources: src.Resources, MinStorageGB: info.GetMinStorageGb(), CreatedAt: a.CreatedAt, CompletedAt: a.CompletedAt,
	}
	if info.GetArch() != "" {
		v.Arch = info.GetArch()
	}
	if info.GetCreatedUnix() > 0 {
		t := time.Unix(info.GetCreatedUnix(), 0).UTC()
		v.CapturedAt = &t
	}
	v.Device.ID, v.Device.Name, v.Device.Hostname, v.Device.Exists = a.SourceDeviceID, a.SourceDeviceName, a.SourceHostname, a.DeviceExists
	if a.OrphanedAt != nil && st.OrphanBackupRetentionDays > 0 && !a.DeviceExists {
		t := a.OrphanedAt.AddDate(0, 0, st.OrphanBackupRetentionDays)
		v.ExpiresAt = &t
	}
	return v
}

// ListOffNodeBackups returns off-node backups visible to the principal
// (admins: all with all=true, or one owner).
func (s *Service) ListOffNodeBackups(ctx context.Context, p Principal, owner string, all bool) ([]*OffNodeBackupView, error) {
	filter := p.User.ID
	if p.IsAdmin() {
		filter = owner
		if owner == "" && !all {
			filter = p.User.ID
		}
	}
	list, err := s.store.ListArtifacts(ctx, store.ArtifactPurposeBackup, filter)
	if err != nil {
		return nil, err
	}
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	out := []*OffNodeBackupView{}
	for _, a := range list {
		out = append(out, s.offNodeView(a, st))
	}
	return out, nil
}

// offNodeBackup returns an off-node backup the principal may use.
func (s *Service) offNodeBackup(ctx context.Context, p Principal, id string) (*store.Artifact, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, model.Errf(model.CodeNotFound, "backup not found")
	}
	a, err := s.store.GetArtifact(ctx, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (a.Purpose != store.ArtifactPurposeBackup || (!p.IsAdmin() && a.OwnerID != p.User.ID))) {
		return nil, model.Errf(model.CodeNotFound, "backup not found")
	}
	return a, err
}

// GetOffNodeBackup returns one off-node backup.
func (s *Service) GetOffNodeBackup(ctx context.Context, p Principal, id string) (*OffNodeBackupView, error) {
	a, err := s.offNodeBackup(ctx, p, id)
	if err != nil {
		return nil, err
	}
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	return s.offNodeView(a, st), nil
}

// RenameOffNodeBackup changes the name of an off-node backup.
func (s *Service) RenameOffNodeBackup(ctx context.Context, p Principal, id, name string) (*OffNodeBackupView, error) {
	a, err := s.offNodeBackup(ctx, p, id)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 64 {
		return nil, model.Errf(model.CodeValidation, "name is required (max 64 characters)")
	}
	if err := s.store.RenameArtifact(ctx, a.ID, name); err != nil {
		return nil, err
	}
	return s.GetOffNodeBackup(ctx, p, id)
}

// DeleteOffNodeBackup deletes an off-node backup (the local copy on the
// node, if the device still has it, stays).
func (s *Service) DeleteOffNodeBackup(ctx context.Context, p Principal, id string) error {
	a, err := s.offNodeBackup(ctx, p, id)
	if err != nil {
		return err
	}
	if inUse, err := s.store.ArtifactRestoreInUse(ctx, a.ID); err != nil {
		return err
	} else if inUse {
		return model.Errf(model.CodeConflict, "a device is being restored from this backup")
	}
	if err := s.deleteArtifact(ctx, a); err != nil {
		return err
	}
	s.store.Audit(ctx, p.User.ID, "backup.delete", a.ID, map[string]any{"device": a.SourceDeviceName})
	if a.DeviceExists {
		if d, err := s.store.GetDevice(ctx, a.SourceDeviceID); err == nil {
			s.pushDevice(d)
			s.publishDevice(ctx, d)
		}
	}
	return nil
}

// BackupDownload is an off-node backup opened for an HTTPS download.
type BackupDownload struct {
	Filename    string
	ContentType string
	Size        int64 // total payload size
	Offset      int64
	SHA256      string
	Body        io.ReadCloser
}

// RangeError: the requested range starts outside of the backup (HTTP 416).
type RangeError struct{ Size int64 }

func (e *RangeError) Error() string { return "range outside of the backup" }

// OpenBackupDownload opens an off-node backup payload for its owner (or an
// admin), starting at offset.
func (s *Service) OpenBackupDownload(ctx context.Context, p Principal, id string, offset int64) (*BackupDownload, error) {
	a, err := s.offNodeBackup(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if a.State != store.ArtifactReady {
		return nil, model.Errf(model.CodeConflict, "the backup is not stored completely yet")
	}
	if offset < 0 || (offset > 0 && offset >= a.SizeBytes) {
		return nil, &RangeError{Size: a.SizeBytes}
	}
	rc, err := s.openArtifact(ctx, a, offset)
	if err != nil {
		return nil, err
	}
	info := parseInfo(a.Info)
	name := a.SourceHostname
	if name == "" {
		name = "backup"
	}
	date := a.CreatedAt.UTC().Format("20060102-1504")
	dl := &BackupDownload{Filename: name + "-" + date + ".tar", ContentType: "application/x-tar", Size: a.SizeBytes, Offset: offset, SHA256: a.SHA256, Body: rc}
	if info.GetCompression() == "zstd" {
		dl.Filename += ".zst"
		dl.ContentType = "application/zstd"
	}
	s.store.Audit(ctx, p.User.ID, "backup.download", a.ID, map[string]any{"device": a.SourceDeviceName, "offset": offset})
	return dl, nil
}

// RestoreBackupRequest is the body of POST /api/backups/{id}/restore: the
// new device. Template, driver and arch come from the backup.
type RestoreBackupRequest struct {
	Name          string           `json:"name"`
	NodeID        string           `json:"node_id"`
	Resources     *model.Resources `json:"resources"`
	Services      *[]string        `json:"services"`
	Exposure      string           `json:"exposure"`
	Allowlist     []string         `json:"allowlist"`
	TTLHours      int              `json:"ttl_hours"`
	Power         string           `json:"power"`
	NetworkPolicy string           `json:"network_policy"`
}

// RestoreBackupAsDevice creates a new device from an off-node backup, on a
// node with the same driver and arch. Quotas apply as for a new device.
func (s *Service) RestoreBackupAsDevice(ctx context.Context, p Principal, id string, req RestoreBackupRequest) (*DeviceView, error) {
	a, err := s.offNodeBackup(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if a.State != store.ArtifactReady {
		return nil, model.Errf(model.CodeConflict, "the backup is not stored completely yet")
	}
	var src deviceSource
	if err := json.Unmarshal(a.Source, &src); err != nil || len(src.TemplateSpec) == 0 {
		return nil, model.Errf(model.CodeConflict, "the backup lacks the data to recreate its device")
	}
	var ts templateSnapshot
	if err := json.Unmarshal(src.TemplateSpec, &ts); err != nil {
		return nil, model.Errf(model.CodeConflict, "the backup lacks the data to recreate its device")
	}
	info := parseInfo(a.Info)
	arch := info.GetArch()
	if arch == "" {
		arch = src.Arch
	}
	// The device is restored by its original driver; this template only
	// describes it (the image is not used).
	tpl := &catalog.Template{
		ID: ts.ID, Name: src.TemplateName, Family: ts.Family, Version: ts.Version, Icon: ts.Icon,
		GuestProfile: ts.GuestProfile, Readiness: ts.Readiness, DefaultUser: ts.DefaultUser,
		SupportedServices: src.Services, ServicePorts: src.ServicePorts, Params: artifactTemplateParams(ts.Params, info),
		Images:           map[string]catalog.Image{a.Driver: ts.Image},
		MinResources:     catalog.Resources{VCPUs: 1, RAMMB: 128, StorageGB: max(info.GetMinStorageGb(), 1)},
		DefaultResources: catalog.Resources{VCPUs: src.Resources.VCPUs, CPUCapPercent: src.Resources.CPUCapPercent, RAMMB: src.Resources.RAMMB, StorageGB: max(src.Resources.StorageGB, info.GetMinStorageGb())},
	}
	if arch != "" {
		tpl.Arch = []string{arch}
	}
	if tpl.Name == "" {
		tpl.Name = ts.ID
	}
	backend := info.GetBackend()
	if backend == "" {
		backend = deviceBackend(src.Params, src.TemplateSpec)
	}
	cr := CreateDeviceRequest{
		Name: req.Name, TemplateID: ts.ID, Driver: a.Driver, NodeID: req.NodeID, Resources: req.Resources,
		Services: req.Services, Exposure: req.Exposure, Allowlist: req.Allowlist, TTLHours: req.TTLHours, Power: req.Power,
		Params: src.Params, NetworkPolicy: req.NetworkPolicy,
	}
	if cr.Services == nil {
		svcs := append([]string{}, src.Services...)
		cr.Services = &svcs
	}
	if cr.NetworkPolicy == "" {
		cr.NetworkPolicy = src.NetworkPolicy
	}
	if strings.TrimSpace(cr.Name) == "" {
		cr.Name = a.SourceDeviceName + " restored"
	}
	v, err := s.createDevice(ctx, p, cr, tpl, deviceOrigin{
		RestoreArtifactID: a.ID, PasswordEnc: src.PasswordEnc, Username: src.Username, Backend: backend,
		NeedBackupArtifacts: true,
	})
	if err != nil {
		return nil, err
	}
	s.store.Audit(ctx, p.User.ID, "backup.restore_new", v.ID, map[string]any{"backup": a.ID, "hostname": v.Hostname})
	return v, nil
}
