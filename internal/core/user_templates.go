package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"github.com/google/uuid"

	"github.com/finn-freitag/tossbox/internal/catalog"
	"github.com/finn-freitag/tossbox/internal/events"
	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/scheduler"
	"github.com/finn-freitag/tossbox/internal/store"
)

// userTemplatePrefix marks personal template ids in template_id fields.
const userTemplatePrefix = "user:"

// SaveTemplateRequest is the body of POST /api/devices/{id}/save-as-template.
type SaveTemplateRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Generalize: reset machine identity (machine-id, SSH host keys,
	// cloud-init state, ...) so devices created from it get their own.
	Generalize bool `json:"generalize"`
	// BackupID: capture this ready local backup instead of the current disks.
	BackupID string `json:"backup_id"`
}

// UserTemplateView is the API form of a personal template.
type UserTemplateView struct {
	ID          string   `json:"id"`
	TemplateID  string   `json:"template_id"` // "user:<id>", for POST /api/devices
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Owner       OwnerRef `json:"owner"`
	// State: capturing, ready or failed.
	State        string            `json:"state"`
	Message      string            `json:"message,omitempty"`
	Error        string            `json:"error,omitempty"`
	Shared       bool              `json:"shared"`
	BasedOn      Ref               `json:"based_on"`
	Driver       string            `json:"driver"`
	Arch         string            `json:"arch"`
	Family       string            `json:"family"`
	Generalized  bool              `json:"generalized"`
	MinStorageGB int64             `json:"min_storage_gb"`
	Resources    catalog.Resources `json:"default_resources"`
	SizeBytes    int64             `json:"size_bytes"`
	DoneBytes    int64             `json:"done_bytes"`
	TotalBytes   int64             `json:"total_bytes"`
	// SourceDeviceID: the device being captured (while capturing).
	SourceDeviceID string    `json:"source_device_id,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

func userTemplateView(t *store.UserTemplate) *UserTemplateView {
	var tpl catalog.Template
	_ = json.Unmarshal(t.Template, &tpl)
	v := &UserTemplateView{
		ID: t.ID, TemplateID: userTemplatePrefix + t.ID, Name: t.Name, Description: t.Description,
		Owner: OwnerRef{ID: t.OwnerID, Username: t.OwnerName}, State: t.State, Message: t.Message, Error: t.Error,
		Shared: t.Shared, BasedOn: Ref{ID: t.BasedOnTemplateID, Name: tpl.Name}, Driver: t.Driver, Arch: t.Arch, Family: t.Family,
		Generalized: t.Generalized, MinStorageGB: t.MinStorageGB, Resources: tpl.DefaultResources,
		SizeBytes: t.SizeBytes, DoneBytes: t.DoneBytes, TotalBytes: t.TotalBytes, CreatedAt: t.CreatedAt,
	}
	if t.State == store.TemplateCapturing {
		v.SourceDeviceID = t.SourceDeviceID
	}
	return v
}

// SaveAsTemplate captures an image of the device (current disks or a ready
// local backup) and makes it a personal template of the caller.
func (s *Service) SaveAsTemplate(ctx context.Context, p Principal, id string, req SaveTemplateRequest) (*UserTemplateView, error) {
	// Owner and admins only: the template becomes the caller's own.
	d, _, err := s.AuthorizeDevice(ctx, p, id, RoleOwner)
	if err != nil {
		return nil, err
	}
	if d.Deleting {
		return nil, model.Errf(model.CodeConflict, "device is being deleted")
	}
	if err := s.checkNotMoving(ctx, d); err != nil {
		return nil, err
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || utf8.RuneCountInString(req.Name) > 100 {
		return nil, model.Errf(model.CodeValidation, "name is required (max 100 characters)")
	}
	if utf8.RuneCountInString(req.Description) > 1000 {
		return nil, model.Errf(model.CodeValidation, "description is longer than 1000 characters")
	}
	if s.blobs == nil {
		return nil, model.Errf(model.CodeConflict, "off-node storage is not configured on this dashboard")
	}
	n, err := s.store.GetNode(ctx, d.NodeID)
	if err != nil {
		return nil, model.Errf(model.CodeConflict, "the device has no node")
	}
	caps := parseCaps(n.Capabilities)
	if !driverInfo(caps, d.Driver).ImageCapture {
		return nil, model.Errf(model.CodeConflict, "the %s driver on this device's node can't save devices as templates (it needs a newer tb-agent)", d.Driver)
	}
	if req.BackupID != "" {
		b := d.Backup(req.BackupID)
		if b == nil || b.Internal || (b.NodeID != "" && b.NodeID != d.NodeID) {
			return nil, model.Errf(model.CodeNotFound, "backup not found")
		}
		if b.State != store.BackupReady {
			return nil, model.Errf(model.CodeConflict, "only ready backups can be saved as template")
		}
	}
	if caps, err := s.store.ListDeviceCaptures(ctx, d.ID); err == nil && len(caps) >= 3 {
		return nil, model.Errf(model.CodeConflict, "this device is already being saved as template %d times; wait for them to finish", len(caps))
	}
	if err := s.checkArtifactQuota(ctx, p.User); err != nil {
		return nil, err
	}

	// Template data: the device's template (catalog or personal), else its snapshot.
	var ts templateSnapshot
	_ = json.Unmarshal(d.TemplateSpec, &ts)
	base := &catalog.Template{ID: ts.ID, Name: d.TemplateName, Family: ts.Family, Version: ts.Version, Icon: ts.Icon,
		GuestProfile: ts.GuestProfile, Readiness: ts.Readiness, DefaultUser: ts.DefaultUser, Params: ts.Params,
		MinResources: catalog.Resources{VCPUs: 1, RAMMB: 256}}
	for _, svc := range d.Services {
		base.SupportedServices = append(base.SupportedServices, svc.Name)
	}
	basedOn, basedVer := d.TemplateID, ts.Version
	if t, _, err := s.resolveTemplate(ctx, Principal{User: &store.User{Role: model.RoleAdmin}}, d.TemplateID); err == nil {
		cp := *t
		base = &cp
		if strings.HasPrefix(d.TemplateID, userTemplatePrefix) {
			if ut, err := s.store.GetUserTemplate(ctx, strings.TrimPrefix(d.TemplateID, userTemplatePrefix)); err == nil {
				basedOn, basedVer = ut.BasedOnTemplateID, ut.BasedOnVersion
			}
		}
	}
	// A personal template is one image of one driver and arch: drop the
	// catalog's images and arch variants and keep the params the device
	// actually ran with (those of its node's arch variant).
	base.Images, base.Source, base.Arch, base.ArchVariants = nil, "", nil, nil
	if len(ts.Params) > 0 {
		base.Params = ts.Params
	}
	base.License = false
	base.DefaultResources = catalog.Resources{VCPUs: d.Res.VCPUs, CPUCapPercent: d.Res.CPUCapPercent, RAMMB: d.Res.RAMMB, StorageGB: d.Res.StorageGB}
	base.MinResources.StorageGB = max(base.MinResources.StorageGB, d.Res.StorageGB)
	raw, _ := json.Marshal(base)

	t := &store.UserTemplate{
		ID: uuid.NewString(), OwnerID: p.User.ID, Name: req.Name, Description: strings.TrimSpace(req.Description),
		BasedOnTemplateID: basedOn, BasedOnVersion: basedVer, Driver: d.Driver, Arch: caps.Arch, Backend: deviceBackend(d.Params, d.TemplateSpec),
		Family: d.TemplateFamily, Generalized: req.Generalize, MinStorageGB: d.Res.StorageGB, Template: raw,
		SourceDeviceID: d.ID, CaptureID: uuid.NewString(), CaptureBackupID: req.BackupID,
	}
	a := &store.Artifact{ID: uuid.NewString(), Kind: store.ArtifactKindImage, Purpose: store.ArtifactPurposeTemplate,
		OwnerID: p.User.ID, Driver: d.Driver, SourceDeviceID: d.ID, SourceDeviceName: d.Name, SourceHostname: d.Hostname,
		SourceNodeID: d.NodeID, SourceBackupID: req.BackupID, Name: req.Name}
	if err := s.store.InsertUserTemplate(ctx, t, a); err != nil {
		return nil, notFoundAsDeleting(err)
	}
	s.store.Audit(ctx, p.User.ID, "template.capture", t.ID, map[string]any{"device": d.ID, "name": t.Name, "generalize": req.Generalize})
	if d, err = s.store.GetDevice(ctx, d.ID); err == nil {
		s.pushDevice(d)
		s.publishDevice(ctx, d)
	}
	t, err = s.store.GetUserTemplate(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	return userTemplateView(t), nil
}

// captureSpecs lists the image captures of a device for its spec.
func (s *Service) captureSpecs(ctx context.Context, d *store.Device, ts *tokenSet) []*agentv1.ImageCaptureSpec {
	list, err := s.store.ListDeviceCaptures(ctx, d.ID)
	if err != nil {
		return nil
	}
	var out []*agentv1.ImageCaptureSpec
	for _, t := range list {
		if t.ArtifactID == "" || t.ArtifactState == store.ArtifactReady {
			continue
		}
		out = append(out, &agentv1.ImageCaptureSpec{
			CaptureId: t.CaptureID, BackupId: t.CaptureBackupID, Generalize: t.Generalized,
			Target: &agentv1.ArtifactTarget{ArtifactId: t.ArtifactID, UploadToken: ts.get(t.ArtifactID, DirUpload, true)},
		})
	}
	return out
}

// applyCaptureReports handles node-reported image captures.
func (s *Service) applyCaptureReports(ctx context.Context, d *store.Device, in []*agentv1.ImageCaptureStatus) bool {
	if len(in) == 0 {
		return false
	}
	list, err := s.store.ListDeviceCaptures(ctx, d.ID)
	if err != nil {
		return false
	}
	changed := false
	for _, st := range in {
		for _, t := range list {
			if t.CaptureID != st.GetCaptureId() || t.ArtifactID != st.GetArtifactId() {
				continue
			}
			switch st.GetState() {
			case agentv1.CaptureState_CAPTURE_STATE_FAILED:
				msg := st.GetError()
				if msg == "" {
					msg = "capture failed"
				}
				if ok, _ := s.store.FinishUserTemplate(ctx, t.ID, store.TemplateFailed, msg, "", "", 0); ok {
					s.store.FailArtifact(ctx, t.ArtifactID, msg)
					s.events.CaptureFailed(events.Audience{OwnerID: t.OwnerID}, events.Failure{DeviceID: d.ID, DeviceName: d.Name, ID: t.ID, Error: msg})
					changed = true
				}
			case agentv1.CaptureState_CAPTURE_STATE_READY:
				changed = s.finishCapture(ctx, t) || changed
			default:
				s.store.SetUserTemplateMessage(ctx, t.ID, st.GetMessage())
				s.store.UpdateArtifactProgress(ctx, t.ArtifactID, store.ArtifactProgress{Message: st.GetMessage(), DoneBytes: st.GetDoneBytes(), TotalBytes: st.GetTotalBytes()})
			}
		}
	}
	return changed
}

// finishCapture marks a template ready once its artifact is complete.
func (s *Service) finishCapture(ctx context.Context, t *store.UserTemplate) bool {
	a, err := s.store.GetArtifact(ctx, t.ArtifactID)
	if err != nil || a.State != store.ArtifactReady {
		return false
	}
	info := parseInfo(a.Info)
	ok, err := s.store.FinishUserTemplate(ctx, t.ID, store.TemplateReady, "", info.GetArch(), info.GetBackend(), info.GetMinStorageGb())
	if err == nil && ok {
		s.log.Info("template captured", "template", t.ID, "name", t.Name)
		f := events.Failure{DeviceID: t.SourceDeviceID, ID: t.ID}
		if d, err := s.store.GetDevice(ctx, t.SourceDeviceID); err == nil {
			f.DeviceName = d.Name
		}
		s.events.TemplateReady(events.Audience{OwnerID: t.OwnerID}, f)
	}
	return ok
}

// templateArtifactReady is the artifact hook for captured images.
func (s *Service) templateArtifactReady(ctx context.Context, a *store.Artifact) {
	if a.Purpose != store.ArtifactPurposeTemplate {
		return
	}
	if t, err := s.store.UserTemplateByArtifact(ctx, a.ID); err == nil {
		if s.finishCapture(ctx, t) {
			s.store.BumpRevision(ctx, t.SourceDeviceID) // drops the capture from the spec
		}
	}
}

// userTemplate returns a personal template the principal may see.
func (s *Service) userTemplate(ctx context.Context, p Principal, id string) (*store.UserTemplate, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, model.Errf(model.CodeNotFound, "template not found")
	}
	t, err := s.store.GetUserTemplate(ctx, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !p.IsAdmin() && t.OwnerID != p.User.ID && !(t.Shared && t.State == store.TemplateReady)) {
		return nil, model.Errf(model.CodeNotFound, "template not found")
	}
	return t, err
}

// userTemplateForCreate turns a ready personal template into a template
// for CreateDevice: its image is the artifact (artifact:<id>).
func (s *Service) userTemplateForCreate(ctx context.Context, p Principal, id string) (*catalog.Template, deviceOrigin, error) {
	t, err := s.userTemplate(ctx, p, id)
	if err != nil {
		return nil, deviceOrigin{}, model.Errf(model.CodeValidation, "unknown template %q", userTemplatePrefix+id)
	}
	if t.State != store.TemplateReady || t.ArtifactID == "" || t.ArtifactState != store.ArtifactReady {
		return nil, deviceOrigin{}, model.Errf(model.CodeConflict, "template %s is not ready", t.Name)
	}
	return userCatalogTemplate(t), deviceOrigin{QuotaTemplateID: t.BasedOnTemplateID, Backend: t.Backend, NeedImageCapture: true}, nil
}

func userCatalogTemplate(t *store.UserTemplate) *catalog.Template {
	var tpl catalog.Template
	_ = json.Unmarshal(t.Template, &tpl)
	info := parseInfo(t.Info)
	tpl.ID, tpl.Name, tpl.Description, tpl.Family = userTemplatePrefix+t.ID, t.Name, t.Description, t.Family
	tpl.Version = t.CreatedAt.UTC().Format("20060102150405")
	tpl.Images = map[string]catalog.Image{t.Driver: {URL: "artifact:" + t.ArtifactID, Format: info.GetFormat(), SHA256: t.SHA256}}
	tpl.Source = "user"
	tpl.Params = artifactTemplateParams(tpl.Params, info)
	tpl.ArchVariants = nil // single-arch: only nodes with t.Driver and t.Arch
	if t.Arch != "" {
		tpl.Arch = []string{t.Arch}
	}
	tpl.MinResources.StorageGB = max(tpl.MinResources.StorageGB, t.MinStorageGB)
	tpl.DefaultResources.StorageGB = max(tpl.DefaultResources.StorageGB, tpl.MinResources.StorageGB)
	if tpl.MinResources.VCPUs <= 0 {
		tpl.MinResources.VCPUs = 1
	}
	if tpl.DefaultUser == "" {
		tpl.DefaultUser = "tossbox"
	}
	if tpl.Readiness == "" {
		tpl.Readiness = "none"
	}
	return &tpl
}

// userTemplateViews returns the ready personal templates usable by the
// principal as template views for the create form.
func (s *Service) userTemplateViews(ctx context.Context, p Principal, st model.Settings, nodes []scheduler.Node) []*TemplateView {
	list, err := s.store.ListUserTemplates(ctx, p.User.ID, true)
	if err != nil {
		return nil
	}
	out := []*TemplateView{}
	for _, t := range list {
		if t.State != store.TemplateReady || t.ArtifactState != store.ArtifactReady {
			continue
		}
		if !model.Allows(p.User.Quota.AllowedTemplates, t.BasedOnTemplateID) || !model.Allows(p.User.Quota.AllowedDrivers, t.Driver) {
			continue
		}
		tpl := userCatalogTemplate(t)
		avail := []string{}
		for _, n := range nodes {
			c, ok := n.Drivers[t.Driver]
			if n.Online && !n.Draining && ok && c.Healthy && c.ImageCapture && c.OffersBackend(t.Backend) && (t.Arch == "" || n.Arch == "" || n.Arch == t.Arch) {
				avail = []string{t.Driver}
				break
			}
		}
		src := "user"
		if t.OwnerID != p.User.ID {
			src = "shared"
		}
		out = append(out, &TemplateView{
			ID: tpl.ID, Name: tpl.Name, Description: tpl.Description, Family: tpl.Family, Version: tpl.Version, Icon: tpl.Icon,
			CompatibleDrivers: []string{t.Driver}, AvailableDrivers: avail,
			SupportedServices: nonNil(tpl.SupportedServices), DefaultServices: DefaultServicesFor(tpl, st),
			MinResources: tpl.MinResources, DefaultResources: tpl.DefaultResources, Source: src, GPU: tpl.Params["gpu"],
			Arch: nonNil(tpl.Archs()), ArchDrivers: archDrivers(tpl),
		})
	}
	return out
}

// ListUserTemplates returns personal templates: the caller's own and shared
// ones; admins with all=true get every template.
func (s *Service) ListUserTemplates(ctx context.Context, p Principal, all bool) ([]*UserTemplateView, error) {
	owner := p.User.ID
	if p.IsAdmin() && all {
		owner = ""
	}
	list, err := s.store.ListUserTemplates(ctx, owner, true)
	if err != nil {
		return nil, err
	}
	out := []*UserTemplateView{}
	for _, t := range list {
		out = append(out, userTemplateView(t))
	}
	return out, nil
}

// GetUserTemplate returns one personal template.
func (s *Service) GetUserTemplate(ctx context.Context, p Principal, id string) (*UserTemplateView, error) {
	t, err := s.userTemplate(ctx, p, id)
	if err != nil {
		return nil, err
	}
	return userTemplateView(t), nil
}

// UpdateUserTemplateRequest is the body of PATCH /api/user-templates/{id}.
type UpdateUserTemplateRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	// Shared: offer the template to all users (admins only).
	Shared *bool `json:"shared"`
}

// UpdateUserTemplate renames or (admins) shares a template.
func (s *Service) UpdateUserTemplate(ctx context.Context, p Principal, id string, req UpdateUserTemplateRequest) (*UserTemplateView, error) {
	t, err := s.userTemplate(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if t.OwnerID != p.User.ID && !p.IsAdmin() {
		return nil, model.Errf(model.CodeForbidden, "only the owner can change this template")
	}
	name, desc, shared := t.Name, t.Description, t.Shared
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
		if name == "" || utf8.RuneCountInString(name) > 100 {
			return nil, model.Errf(model.CodeValidation, "name is required (max 100 characters)")
		}
	}
	if req.Description != nil {
		desc = strings.TrimSpace(*req.Description)
		if utf8.RuneCountInString(desc) > 1000 {
			return nil, model.Errf(model.CodeValidation, "description is longer than 1000 characters")
		}
	}
	if req.Shared != nil && *req.Shared != shared {
		if !p.IsAdmin() {
			return nil, model.Errf(model.CodeForbidden, "only administrators can share templates with everyone")
		}
		shared = *req.Shared
	}
	if err := s.store.UpdateUserTemplateMeta(ctx, t.ID, name, desc, shared); err != nil {
		return nil, err
	}
	s.store.Audit(ctx, p.User.ID, "template.update", t.ID, map[string]any{"name": name, "shared": shared})
	return s.GetUserTemplate(ctx, p, id)
}

// DeleteUserTemplate deletes a template and its image. While devices are
// still being created from it (downloading the image) it is in use (409).
// Existing devices keep working: nodes have their own copy of the image.
// A capture in progress is cancelled.
func (s *Service) DeleteUserTemplate(ctx context.Context, p Principal, id string) error {
	t, err := s.userTemplate(ctx, p, id)
	if err != nil {
		return err
	}
	if t.OwnerID != p.User.ID && !p.IsAdmin() {
		return model.Errf(model.CodeForbidden, "only the owner can delete this template")
	}
	if t.ArtifactID != "" {
		if inUse, err := s.store.ArtifactRestoreInUse(ctx, t.ArtifactID); err != nil {
			return err
		} else if inUse {
			return model.Errf(model.CodeConflict, "devices are being created from this template right now; try again when they are running")
		}
	}
	if err := s.store.DeleteUserTemplate(ctx, t.ID); err != nil {
		return err
	}
	if t.ArtifactID != "" {
		if a, err := s.store.GetArtifact(ctx, t.ArtifactID); err == nil {
			s.deleteArtifact(ctx, a)
		}
	}
	if t.State == store.TemplateCapturing && t.SourceDeviceID != "" {
		if s.store.BumpRevision(ctx, t.SourceDeviceID) == nil {
			if d, err := s.store.GetDevice(ctx, t.SourceDeviceID); err == nil {
				s.pushDevice(d)
			}
		}
	}
	s.store.Audit(ctx, p.User.ID, "template.delete", t.ID, map[string]any{"name": t.Name})
	return nil
}

// appendUserTemplates adds personal templates to a template list.
func (s *Service) appendUserTemplates(ctx context.Context, p Principal, st model.Settings, nodes []scheduler.Node, list []*TemplateView) []*TemplateView {
	return slices.Concat(list, s.userTemplateViews(ctx, p, st, nodes))
}
