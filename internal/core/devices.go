package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"github.com/finn-freitag/tossbox/internal/catalog"
	"github.com/finn-freitag/tossbox/internal/hostname"
	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/notify"
	"github.com/finn-freitag/tossbox/internal/scheduler"
	"github.com/finn-freitag/tossbox/internal/secrets"
	"github.com/finn-freitag/tossbox/internal/store"
	"github.com/google/uuid"
)

// Principal is the authenticated caller.
type Principal struct {
	User     *store.User
	ViaToken bool // authenticated with an API token (automation)
}

// IsAdmin reports whether the caller is an admin.
func (p Principal) IsAdmin() bool { return p.User != nil && p.User.Role == model.RoleAdmin }

// CreateDeviceRequest is the body of POST /api/devices.
type CreateDeviceRequest struct {
	Name       string            `json:"name"`
	TemplateID string            `json:"template_id"`
	Driver     string            `json:"driver"`
	NodeID     string            `json:"node_id"`
	Resources  *model.Resources  `json:"resources"`
	Services   *[]string         `json:"services"`
	Exposure   string            `json:"exposure"`
	Allowlist  []string          `json:"allowlist"`
	TTLHours   int               `json:"ttl_hours"`
	License    *LicenseRequest   `json:"license"`
	Power      string            `json:"power"`
	Params     map[string]string `json:"params"`
	// NetworkPolicy: internet (default) or offline.
	NetworkPolicy string `json:"network_policy"`
	// GPU: share the node's GPU with the device. nil = the template's
	// default (param "gpu": required / recommended).
	GPU *bool `json:"gpu"`
	// FolderID puts the device into one of the caller's folders.
	FolderID string `json:"folder_id"`
	// Tags are free-form labels (see NormalizeTags).
	Tags []string `json:"tags"`
	// Priority: low, normal, high or critical (admins only); empty = the
	// folder's default, else normal.
	Priority string `json:"priority"`
	// Preempt allows stopping running devices with a lower priority if no
	// node has room (see 409 no_capacity).
	Preempt bool `json:"preempt"`
}

// LicenseRequest selects the Windows license option.
type LicenseRequest struct {
	Mode    string `json:"mode"` // none | user_key | pool
	Pool    string `json:"pool"`
	UserKey string `json:"user_key"`
}

// templateSnapshot is stored with each device and becomes TemplateSpec.
type templateSnapshot struct {
	ID           string            `json:"id"`
	Version      string            `json:"version"`
	Family       string            `json:"family"`
	GuestProfile string            `json:"guest_profile"`
	Readiness    string            `json:"readiness"`
	DefaultUser  string            `json:"default_user"`
	Image        catalog.Image     `json:"image"`
	Params       map[string]string `json:"params"`
	Icon         string            `json:"icon,omitempty"`
}

// DefaultServicesFor returns the default services of a template: the global
// default services (+ adb, which is always on for Android) that the template supports.
func DefaultServicesFor(t *catalog.Template, st model.Settings) []string {
	out := []string{}
	for _, svc := range model.Services {
		def := slices.Contains(st.DefaultServices, svc) || svc == "adb"
		if def && t.Supports(svc) {
			out = append(out, svc)
		}
	}
	if len(out) == 0 {
		// None of the global defaults applies (e.g. browsers, ChromeOS):
		// use the template's remote access services.
		for _, svc := range []string{"ssh", "rdp", "vnc"} {
			if t.Supports(svc) {
				out = append(out, svc)
			}
		}
	}
	return out
}

// deviceOrigin describes how a device is created besides its template:
// from a catalog template (zero value), a personal template (an image
// artifact) or an off-node backup (restore from an artifact).
type deviceOrigin struct {
	// QuotaTemplateID is checked against the allowed templates (personal
	// templates: the template they are based on).
	QuotaTemplateID string
	// RestoreArtifactID: create the device from this backup artifact.
	RestoreArtifactID string
	// PasswordEnc / Username: keep the source device's credentials.
	PasswordEnc string
	Username    string
	Backend     string
	// Need*: the driver on the node must have these features.
	NeedBackupArtifacts bool
	NeedImageCapture    bool
}

// CreateDevice validates, schedules and creates a device.
func (s *Service) CreateDevice(ctx context.Context, p Principal, req CreateDeviceRequest) (*DeviceView, error) {
	tpl, origin, err := s.resolveTemplate(ctx, p, req.TemplateID)
	if err != nil {
		return nil, err
	}
	return s.createDevice(ctx, p, req, tpl, origin)
}

// resolveTemplate looks up a catalog template or a personal one ("user:<id>").
func (s *Service) resolveTemplate(ctx context.Context, p Principal, id string) (*catalog.Template, deviceOrigin, error) {
	if strings.HasPrefix(id, userTemplatePrefix) {
		return s.userTemplateForCreate(ctx, p, strings.TrimPrefix(id, userTemplatePrefix))
	}
	tpl, ok := s.catalog.Get(id)
	if !ok {
		return nil, deviceOrigin{}, model.Errf(model.CodeValidation, "unknown template %q (GET /api/templates lists the available ones)", id)
	}
	return tpl, deviceOrigin{}, nil
}

func (s *Service) createDevice(ctx context.Context, p Principal, req CreateDeviceRequest, tpl *catalog.Template, origin deviceOrigin) (*DeviceView, error) {
	u := p.User
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return nil, err
	}

	// --- validation
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 100 {
		return nil, model.Errf(model.CodeValidation, "name is required (max 100 characters)")
	}
	host, err := hostname.Slug(req.Name)
	if err != nil {
		return nil, model.Errf(model.CodeValidation, "%v", err)
	}
	if hostname.IsReserved(host, s.reservedLabel()) {
		return nil, model.Errf(model.CodeConflict, "hostname %q is reserved", host)
	}
	quotaTpl := tpl.ID
	if origin.QuotaTemplateID != "" {
		quotaTpl = origin.QuotaTemplateID
	}
	if !model.Allows(u.Quota.AllowedTemplates, quotaTpl) {
		return nil, model.Errf(model.CodeForbidden, "you may not use template %s (allowed: %s)", quotaTpl, strings.Join(u.Quota.AllowedTemplates, ", "))
	}
	var drivers []string
	if req.Driver != "" {
		if !slices.Contains(tpl.Drivers(), req.Driver) {
			return nil, model.Errf(model.CodeValidation, "template %s doesn't support driver %s (supported: %s)", tpl.ID, req.Driver, strings.Join(tpl.Drivers(), ", "))
		}
		if !model.Allows(u.Quota.AllowedDrivers, req.Driver) {
			return nil, model.Errf(model.CodeForbidden, "you may not use driver %s (allowed: %s)", req.Driver, strings.Join(u.Quota.AllowedDrivers, ", "))
		}
		drivers = []string{req.Driver}
	} else {
		for _, d := range tpl.Drivers() {
			if model.Allows(u.Quota.AllowedDrivers, d) {
				drivers = append(drivers, d)
			}
		}
		if len(drivers) == 0 {
			return nil, model.Errf(model.CodeForbidden, "none of the drivers of template %s is allowed for you", tpl.ID)
		}
	}

	res := tpl.DefaultResources
	if req.Resources != nil {
		r := *req.Resources
		if r.VCPUs > 0 {
			res.VCPUs = r.VCPUs
		}
		if r.RAMMB > 0 {
			res.RAMMB = r.RAMMB
		}
		if r.StorageGB > 0 {
			res.StorageGB = r.StorageGB
		}
		res.CPUCapPercent = r.CPUCapPercent
	}
	resources := model.Resources{VCPUs: res.VCPUs, CPUCapPercent: res.CPUCapPercent, RAMMB: res.RAMMB, StorageGB: res.StorageGB}
	if resources.VCPUs < tpl.MinResources.VCPUs || resources.RAMMB < tpl.MinResources.RAMMB || resources.StorageGB < tpl.MinResources.StorageGB {
		return nil, model.Errf(model.CodeValidation, "resources below the minimum of template %s: requested %d vCPU, %d MB RAM, %d GB storage; minimum %d vCPU, %d MB RAM, %d GB storage",
			tpl.ID, resources.VCPUs, resources.RAMMB, resources.StorageGB, tpl.MinResources.VCPUs, tpl.MinResources.RAMMB, tpl.MinResources.StorageGB)
	}
	if resources.CPUCapPercent < 0 || resources.CPUCapPercent > 100 {
		return nil, model.Errf(model.CodeValidation, "cpu_cap_percent must be between 0 and 100, got %d", resources.CPUCapPercent)
	}

	// Without an explicit list the device gets the default services the
	// chosen driver offers (wantServices, narrowed after scheduling): a
	// service the template supports but the driver lacks (vnc on Incus VMs,
	// Proxmox, Hyper-V) must not block or distort the placement.
	var services, wantServices []string
	if req.Services == nil {
		wantServices = DefaultServicesFor(tpl, st)
	} else {
		for _, svc := range *req.Services {
			if !model.IsService(svc) {
				return nil, model.Errf(model.CodeValidation, "unknown service %q (known: %s)", svc, strings.Join(model.Services, ", "))
			}
			if !tpl.Supports(svc) {
				return nil, model.Errf(model.CodeValidation, "template %s doesn't support service %s (supported: %s)", tpl.ID, svc, strings.Join(tpl.SupportedServices, ", "))
			}
			if !slices.Contains(services, svc) {
				services = append(services, svc)
			}
		}
	}

	if req.Exposure == "" {
		req.Exposure = model.ExposurePublic
	}
	if !slices.Contains(model.Exposures, req.Exposure) {
		return nil, model.Errf(model.CodeValidation, "exposure must be public, tailscale or none, got %q", req.Exposure)
	}
	if !model.Allows(u.Quota.AllowedExposures, req.Exposure) {
		return nil, model.Errf(model.CodeForbidden, "you may not use exposure %s (allowed: %s)", req.Exposure, strings.Join(u.Quota.AllowedExposures, ", "))
	}
	if req.Exposure == model.ExposureTailscale && s.cfg.GatewayTailscaleAddress == "" {
		return nil, model.Errf(model.CodeValidation, "tailscale exposure is not configured on this dashboard (TOSSBOX_GATEWAY_TAILSCALE_ADDRESS)")
	}
	checkPublic := func(services []string) error {
		if req.Exposure == model.ExposurePublic && slices.Contains(services, "vnc") && !st.PublicVNCAllowed {
			return model.Errf(model.CodeForbidden, "public VNC is disabled by the administrator; use tailscale exposure or Guacamole")
		}
		if req.Exposure == model.ExposurePublic && slices.Contains(services, "adb") && !st.PublicADBAllowed {
			return model.Errf(model.CodeForbidden, "public ADB is disabled by the administrator (adb has no authentication); use tailscale or none exposure")
		}
		return nil
	}
	if err := checkPublic(services); err != nil {
		return nil, err
	}
	allowlist, err := normalizeAllowlist(req.Allowlist)
	if err != nil {
		return nil, err
	}
	if req.NetworkPolicy == "" {
		req.NetworkPolicy = model.NetworkInternet
	}
	if !slices.Contains(model.NetworkPolicies, req.NetworkPolicy) {
		return nil, model.Errf(model.CodeValidation, "network_policy must be internet or offline, got %q", req.NetworkPolicy)
	}
	gpuMode := tpl.Params["gpu"] // required | recommended | ""
	wantGPU := gpuMode == "required" || gpuMode == "recommended"
	if req.GPU != nil {
		wantGPU = *req.GPU
		if !wantGPU && gpuMode == "required" {
			return nil, model.Errf(model.CodeValidation, "template %s needs a GPU", tpl.ID)
		}
	}

	if req.TTLHours < 0 {
		return nil, model.Errf(model.CodeValidation, "ttl_hours must be >= 0")
	}
	if req.TTLHours == 0 {
		req.TTLHours = st.DefaultTTLHours
	}
	if p.ViaToken && st.APIRequiresTTL && req.TTLHours == 0 {
		return nil, model.Errf(model.CodeValidation, "devices created via API token need ttl_hours > 0")
	}

	lic := LicenseRequest{Mode: "none"}
	if req.License != nil && req.License.Mode != "" {
		lic = *req.License
	}
	licensePool, licenseKey := "", ""
	switch lic.Mode {
	case "none":
	case "user_key", "pool":
		if !tpl.License {
			return nil, model.Errf(model.CodeValidation, "template %s has no license options", tpl.ID)
		}
		if lic.Mode == "user_key" {
			licenseKey = strings.TrimSpace(lic.UserKey)
			if len(licenseKey) < 5 {
				return nil, model.Errf(model.CodeValidation, "license key is required")
			}
		} else {
			if lic.Pool == "" {
				return nil, model.Errf(model.CodeValidation, "license pool is required")
			}
			if !slices.Contains(u.Quota.AllowedLicensePools, lic.Pool) && !p.IsAdmin() {
				return nil, model.Errf(model.CodeForbidden, "you may not use license pool %s (allowed: %s)", lic.Pool, strings.Join(u.Quota.AllowedLicensePools, ", "))
			}
			licensePool = lic.Pool
		}
	default:
		return nil, model.Errf(model.CodeValidation, "license mode must be none, user_key or pool")
	}

	if req.Power == "" {
		req.Power = model.PowerRunning
	}
	if req.Power != model.PowerRunning && req.Power != model.PowerStopped {
		return nil, model.Errf(model.CodeValidation, "power must be running or stopped")
	}
	folder, err := s.folderForDevice(ctx, p, u.ID, req.FolderID)
	if err != nil {
		return nil, err
	}
	tags, err := NormalizeTags(req.Tags)
	if err != nil {
		return nil, err
	}
	ownPrio, err := parseSettablePriority(p, req.Priority)
	if err != nil {
		return nil, err
	}
	var folderPrio *model.Priority
	if folder != nil {
		folderPrio = folder.Priority
	}
	effPrio := model.ResolvePriority(ownPrio, folderPrio)
	stopped := req.Power == model.PowerStopped

	// --- quota, scheduling, allocation (serialized)
	s.createMu.Lock()
	defer s.createMu.Unlock()

	usage, err := s.Usage(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	if err := scheduler.CheckQuota(u.Quota, usage, scheduler.QuotaRequest{Res: resources, TTLHours: req.TTLHours, Stopped: stopped}); err != nil {
		return nil, err
	}
	snaps, _, err := s.nodeSnapshots(ctx)
	if err != nil {
		return nil, err
	}
	// A service must be supported by the template AND the driver: reject
	// services no online node offers for any candidate driver as invalid
	// (instead of a generic no_capacity from the scheduler).
	if offered := driverServices(snaps, drivers); len(offered) > 0 {
		for _, svc := range services {
			if !offered[svc] {
				return nil, model.Errf(model.CodeValidation, "service %s is not supported by driver(s) %s", svc, strings.Join(drivers, ", "))
			}
		}
	}
	sreq := scheduler.Request{
		Family: tpl.Family, Arch: tpl.Arch, Drivers: drivers, NodeID: req.NodeID,
		Res: resources, Services: services, WantServices: wantServices, Supported: tpl.SupportedServices, LicensePool: licensePool,
		NetworkPolicy: req.NetworkPolicy, GPU: wantGPU, Images: map[string]string{}, Stopped: stopped,
		Backend: origin.Backend, NeedBackupArtifacts: origin.NeedBackupArtifacts, NeedImageCapture: origin.NeedImageCapture,
	}
	if origin.RestoreArtifactID == "" {
		// Restored devices don't use the template image. Personal templates
		// have no arch variants: their image is of one driver and arch.
		sreq.Images = schedImages(tpl.Images, tpl.Params)
		if sreq.Backend == "" {
			sreq.Backend = TemplateBackend(tpl.Params)
		}
		for arch := range tpl.ArchVariants {
			imgs, params, _ := tpl.ForArch(arch)
			if sreq.ArchImages == nil {
				sreq.ArchImages = map[string]map[string]string{}
				sreq.ArchBackends = map[string]string{}
			}
			sreq.ArchImages[arch] = schedImages(imgs, params)
			sreq.ArchBackends[arch] = TemplateBackend(params)
		}
	}
	place, err := scheduler.Pick(snaps, sreq, st)
	if err != nil && wantGPU && req.GPU == nil && gpuMode == "recommended" {
		// Recommended only: fall back to no GPU if no node can give one.
		sreq.GPU, wantGPU = false, false
		place, err = scheduler.Pick(snaps, sreq, st)
	}
	var victims []scheduler.DeviceLoad
	if err != nil && !stopped {
		// No node has room: maybe one has if devices with a lower priority stop.
		if pl, v, perr := scheduler.PickWithPreemption(snaps, sreq, st, s.preemptor(p, effPrio, st)); perr == nil {
			place, victims, err = pl, v, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if len(victims) > 0 && !req.Preempt {
		return nil, s.preemptionError(ctx, "no node has room for "+req.Name, place.NodeID, victims, true)
	}
	if req.Services == nil {
		for _, sn := range snaps {
			if sn.ID == place.NodeID {
				services = scheduler.EffectiveServices(sn.Drivers[place.Driver], wantServices, tpl.SupportedServices)
				break
			}
		}
		if len(services) == 0 {
			return nil, model.Errf(model.CodeValidation, "template %s offers no service that driver %s supports", tpl.ID, place.Driver)
		}
		if err := checkPublic(services); err != nil {
			return nil, err
		}
	}
	if wantGPU {
		if err := scheduler.CheckQuota(u.Quota, usage, scheduler.QuotaRequest{GPU: true, TTLHours: req.TTLHours}); err != nil {
			return nil, err
		}
	}
	if place.Driver == "usb-phone" {
		if err := scheduler.CheckQuota(u.Quota, usage, scheduler.QuotaRequest{Phone: true, TTLHours: req.TTLHours}); err != nil {
			return nil, err
		}
	}
	if taken, err := s.store.HostnameTaken(ctx, host); err != nil {
		return nil, err
	} else if taken {
		return nil, model.Errf(model.CodeConflict, "hostname %q is already in use, choose another name", host)
	}
	used, err := s.store.UsedPorts(ctx)
	if err != nil {
		return nil, err
	}
	pts, err := s.ports.Allocate(used, len(services))
	if err != nil {
		return nil, model.Errf(model.CodeNoCapacity, "no free ports: %d needed, %d of %d in the port range %d-%d in use",
			len(services), len(used), s.cfg.PortRangeEnd-s.cfg.PortRangeStart+1, s.cfg.PortRangeStart, s.cfg.PortRangeEnd)
	}

	password, err := secrets.Password(st.PasswordLength)
	if err != nil {
		return nil, err
	}
	pwEnc, err := s.box.Encrypt(password)
	if err != nil {
		return nil, err
	}
	if origin.PasswordEnc != "" {
		pwEnc = origin.PasswordEnc
	}
	keyEnc, err := s.box.Encrypt(licenseKey)
	if err != nil {
		return nil, err
	}
	// Image and params of the node's architecture (arch variants).
	images, params := tpl.Images, tpl.Params
	for _, n := range snaps {
		if n.ID == place.NodeID {
			if imgs, p, ok := tpl.ForArch(n.Arch); ok {
				images, params = imgs, p
			}
			break
		}
	}
	img := images[place.Driver]
	snap, _ := json.Marshal(templateSnapshot{
		ID: tpl.ID, Version: tpl.Version, Family: tpl.Family, GuestProfile: tpl.GuestProfile,
		Readiness: tpl.Readiness, DefaultUser: tpl.DefaultUser, Image: img, Params: params, Icon: tpl.Icon,
	})
	var expires *time.Time
	if req.TTLHours > 0 {
		t := time.Now().Add(time.Duration(req.TTLHours) * time.Hour).UTC()
		expires = &t
	}
	d := &store.Device{
		ID: uuid.NewString(), OwnerID: u.ID, NodeID: place.NodeID, Driver: place.Driver,
		TemplateID: tpl.ID, TemplateName: tpl.Name, TemplateFamily: tpl.Family, TemplateSpec: snap,
		Name: req.Name, Hostname: host, Res: resources, Power: req.Power, State: "pending",
		StatusMessage: "Scheduled", Exposure: req.Exposure, Allowlist: allowlist,
		LicenseMode: lic.Mode, LicensePool: licensePool, LicenseKeyEnc: keyEnc,
		Username: tpl.DefaultUser, PasswordEnc: pwEnc, SSHKeys: u.SSHKeys, ADBKeys: u.ADBKeys, Params: req.Params,
		TTLHours: req.TTLHours, ExpiresAt: expires, Revision: 1,
		NetworkPolicy: req.NetworkPolicy, GPU: wantGPU,
		FolderID: req.FolderID, Tags: tags, Priority: ownPrio,
	}
	if len(victims) > 0 {
		// The device starts when the devices stopped for it have shut down.
		now := time.Now()
		d.Power, d.StartPendingSince = model.PowerStopped, &now
		for _, v := range victims {
			d.StartWaitsFor = append(d.StartWaitsFor, v.ID)
		}
	}
	if origin.Username != "" {
		d.Username = origin.Username
	}
	if origin.RestoreArtifactID != "" {
		d.RestoreRevision, d.RestoreArtifactID = 1, origin.RestoreArtifactID
		d.StatusMessage = "Scheduled (restore from backup)"
		// The restored password counts as revision 0 on the node: drivers
		// that can reset passwords apply the (same) stored password again.
		if n, err := s.store.GetNode(ctx, place.NodeID); err == nil && driverResets(parseCaps(n.Capabilities), place.Driver) {
			d.PasswordRevision = 1
		}
	}
	for i, svc := range services {
		d.Services = append(d.Services, store.Service{Name: svc, InternalPort: tpl.ServicePort(svc), PublicPort: pts[i]})
	}
	if !s.link.Online(place.NodeID) {
		d.StatusMessage = "Waiting for node to connect"
	}
	if err := s.store.InsertDevice(ctx, d); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, model.Errf(model.CodeConflict, "hostname or port conflict, please retry")
		}
		return nil, err
	}
	d, err = s.store.GetDevice(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	s.pushDevice(d)
	s.SyncGateway(ctx)
	s.store.Audit(ctx, u.ID, "device.create", d.ID, map[string]any{"hostname": d.Hostname, "template": tpl.ID, "node": place.NodeID, "driver": place.Driver})
	if len(victims) > 0 {
		s.stopPreempted(ctx, u.ID, victims, "stopped to make room for "+d.Name)
		s.ProcessPendingStarts(ctx)
		if d2, err := s.store.GetDevice(ctx, d.ID); err == nil {
			d = d2
		}
	}
	s.log.Info("device created", "device", d.ID, "hostname", host, "node", place.NodeID, "driver", place.Driver)
	return s.publishDevice(ctx, d), nil
}

// TemplateBackend is the driver backend a template asks for in its params
// ("" = the driver's default): the android backend (redroid, cuttlefish,
// emulator).
func TemplateBackend(params map[string]string) string {
	return params["android.backend"]
}

// deviceBackend is the backend a device runs with: its own "backend"
// param, else the one its template asked for.
func deviceBackend(params map[string]string, spec json.RawMessage) string {
	if b := params["backend"]; b != "" {
		return b
	}
	var ts templateSnapshot
	if json.Unmarshal(spec, &ts) == nil {
		return TemplateBackend(ts.Params)
	}
	return ""
}

// schedImages maps each driver to the image reference the scheduler checks:
// local:<file> if the node needs that file (the image, or a docker-qemu
// boot image), otherwise the image URL.
func schedImages(images map[string]catalog.Image, params map[string]string) map[string]string {
	out := make(map[string]string, len(images))
	for drv, img := range images {
		out[drv] = img.URL
		if local := catalog.LocalImage(drv, img, params); local != "" {
			out[drv] = "local:" + local
		}
	}
	return out
}

// driverServices returns the union of services that online, healthy nodes
// offer for the given drivers.
func driverServices(nodes []scheduler.Node, drivers []string) map[string]bool {
	out := map[string]bool{}
	for _, n := range nodes {
		if !n.Online {
			continue
		}
		for _, drv := range drivers {
			if c, ok := n.Drivers[drv]; ok && c.Healthy {
				for _, svc := range c.Services {
					out[svc] = true
				}
			}
		}
	}
	return out
}

func (s *Service) reservedLabel() string {
	if h := s.cfg.DashboardHost; strings.HasSuffix(h, "."+s.cfg.BaseDomain) {
		return strings.TrimSuffix(h, "."+s.cfg.BaseDomain)
	}
	return ""
}

func normalizeAllowlist(in []string) ([]string, error) {
	out := []string{}
	for _, e := range in {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		p, err := parsePrefix(e)
		if err != nil {
			return nil, model.Errf(model.CodeValidation, "invalid allowlist entry %q (IP or CIDR expected)", e)
		}
		out = append(out, p.String())
	}
	return out, nil
}

// Usage computes a user's resource usage over their devices.
func (s *Service) Usage(ctx context.Context, userID string) (model.Usage, error) {
	devs, err := s.store.ListDevices(ctx, userID)
	if err != nil {
		return model.Usage{}, err
	}
	return usageOf(devs), nil
}

func usageOf(devs []*store.Device) model.Usage {
	var u model.Usage
	for _, d := range devs {
		if d.Deleting {
			continue
		}
		// Machines and storage count every device; vCPUs and RAM only the
		// ones that are on (or about to start).
		u.Machines++
		if d.Reserving() {
			u.VCPUs += d.Res.VCPUs
			u.RAMMB += d.Res.RAMMB
		}
		u.StorageGB += d.Res.StorageGB
		if d.Driver == "usb-phone" {
			u.Phones++
		}
		if d.GPU {
			u.GPUs++
		}
	}
	return u
}

// DeviceView returns the API view of a device for the caller (owners and
// admins also get the device's shares).
func (s *Service) DeviceView(ctx context.Context, p Principal, id string) (*DeviceView, error) {
	d, role, err := s.AuthorizeDevice(ctx, p, id, RoleViewer)
	if err != nil {
		return nil, err
	}
	v := forRole(s.view(ctx, d), role, accessName(p, d, role))
	v.MaxTTLHours = s.ownerMaxTTL(ctx, d)
	if role == RoleOwner {
		if v.Shares, err = s.store.ListDeviceShares(ctx, d.ID); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// ListDevices returns devices visible to the principal: their own and the
// ones shared with them (marked shared). Admins see all devices unless
// all=false; owner filters by user.
//
// A DeviceFilter narrows the list by folder and tags.
func (s *Service) ListDevices(ctx context.Context, p Principal, owner string, all bool, f ...DeviceFilter) ([]*DeviceView, error) {
	out, err := s.listDevices(ctx, p, owner, all)
	if err != nil || len(f) == 0 {
		return out, err
	}
	return f[0].apply(out)
}

// DeviceFilter selects devices by folder and tags (all given tags must match).
type DeviceFilter struct {
	// Folder is a folder ID or name (case-insensitive); "none" = unfiled.
	Folder string
	Tags   []string
}

func (f DeviceFilter) apply(in []*DeviceView) ([]*DeviceView, error) {
	tags, err := NormalizeTags(f.Tags)
	if err != nil {
		return nil, err
	}
	out := make([]*DeviceView, 0, len(in))
	for _, v := range in {
		if f.Folder != "" {
			switch {
			case strings.EqualFold(f.Folder, "none"):
				if v.Folder != nil {
					continue
				}
			case v.Folder == nil || (v.Folder.ID != f.Folder && !strings.EqualFold(v.Folder.Name, f.Folder)):
				continue
			}
		}
		if !slices.ContainsFunc(tags, func(t string) bool { return !slices.Contains(v.Tags, t) }) {
			out = append(out, v)
		}
	}
	return out, nil
}

func (s *Service) listDevices(ctx context.Context, p Principal, owner string, all bool) ([]*DeviceView, error) {
	filter := p.User.ID
	if p.IsAdmin() {
		filter = owner
		if owner == "" && !all {
			filter = p.User.ID
		}
	}
	devs, err := s.store.ListDevices(ctx, filter)
	if err != nil {
		return nil, err
	}
	var shared []*store.Device
	roles := map[string]string{}
	if filter == p.User.ID {
		if shared, roles, err = s.store.ListSharedDevices(ctx, p.User.ID); err != nil {
			return nil, err
		}
	}
	nodes := s.nodeIndex(ctx)
	maxTTL := map[string]int{}
	if users, err := s.store.ListUsers(ctx); err == nil {
		for _, u := range users {
			maxTTL[u.ID] = u.Quota.MaxTTLHours
		}
	}
	out := make([]*DeviceView, 0, len(devs)+len(shared))
	for _, d := range devs {
		v := forRole(s.viewWith(d, nodes), RoleOwner, accessName(p, d, RoleOwner))
		v.MaxTTLHours = maxTTL[d.OwnerID]
		out = append(out, v)
	}
	for _, d := range shared {
		if d.OwnerID == p.User.ID {
			continue
		}
		role, _ := ParseShareRole(roles[d.ID])
		if p.IsAdmin() {
			role = RoleOwner
		}
		v := forRole(s.viewWith(d, nodes), role, accessName(p, d, role))
		v.Shared = true
		v.MaxTTLHours = maxTTL[d.OwnerID]
		out = append(out, v)
	}
	return out, nil
}

func samePriority(a, b *model.Priority) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// ownerMaxTTL returns the device owner's TTL limit (0 = none).
func (s *Service) ownerMaxTTL(ctx context.Context, d *store.Device) int {
	u, err := s.store.GetUser(ctx, d.OwnerID)
	if err != nil {
		return 0
	}
	return u.Quota.MaxTTLHours
}

// UpdateDeviceRequest is the body of PATCH /api/devices/{id}.
type UpdateDeviceRequest struct {
	Power     *string   `json:"power"`
	Name      *string   `json:"name"`
	TTLHours  *int      `json:"ttl_hours"`
	Allowlist *[]string `json:"allowlist"`
	// Tags replace the device's tags (manager).
	Tags *[]string `json:"tags"`
	// FolderID moves the device into a folder of its owner; "" takes it out
	// (owner).
	FolderID *string `json:"folder_id"`
	// Priority: low, normal, high, critical (admins only); "" = inherit
	// from the folder (owner).
	Priority *string `json:"priority"`
	// Preempt: with power "running", stop running devices with a lower
	// priority if the node lacks room (see 409 no_capacity).
	Preempt bool `json:"preempt"`
}

// UpdateDevice applies a PATCH.
func (s *Service) UpdateDevice(ctx context.Context, p Principal, id string, req UpdateDeviceRequest) (*DeviceView, error) {
	// power: user; name, allowlist and tags: manager; ttl_hours, folder
	// and priority: owner.
	need := RoleUser
	if req.Name != nil || req.Allowlist != nil || req.Tags != nil {
		need = RoleManager
	}
	if req.TTLHours != nil || req.FolderID != nil || req.Priority != nil {
		need = RoleOwner
	}
	d, role, err := s.AuthorizeDevice(ctx, p, id, need)
	if err != nil {
		return nil, err
	}
	if d.Deleting {
		return nil, model.Errf(model.CodeConflict, "device is being deleted")
	}
	var up store.DeviceUpdate
	var org store.OrgUpdate
	if req.Tags != nil {
		tags, err := NormalizeTags(*req.Tags)
		if err != nil {
			return nil, err
		}
		org.SetTags, org.Tags = true, tags
	}
	if req.FolderID != nil && *req.FolderID != d.FolderID {
		if _, err := s.folderForDevice(ctx, p, d.OwnerID, *req.FolderID); err != nil {
			return nil, err
		}
		org.SetFolder, org.FolderID = true, *req.FolderID
	}
	if req.Priority != nil {
		// Parse without the admin check: it applies only to real changes (below).
		pr, err := parseSettablePriority(Principal{User: &store.User{Role: model.RoleAdmin}}, *req.Priority)
		if err != nil {
			return nil, err
		}
		if !samePriority(pr, d.Priority) {
			// Only admins assign critical or change a critical device.
			if (d.Priority != nil && *d.Priority >= model.PriorityCritical && !p.IsAdmin()) || (pr != nil && *pr >= model.PriorityCritical && !p.IsAdmin()) {
				return nil, model.Errf(model.CodeForbidden, "only administrators can assign or change the critical priority")
			}
			org.SetPriority, org.Priority = true, pr
		}
	}
	if req.Power != nil {
		if err := s.checkNotMoving(ctx, d); err != nil {
			return nil, err
		}
		if *req.Power != model.PowerRunning && *req.Power != model.PowerStopped {
			return nil, model.Errf(model.CodeValidation, "power must be running or stopped")
		}
		switch {
		case *req.Power == model.PowerRunning && d.Power == model.PowerStopped && !d.RestartPending:
			// Checks the owner's quota and the node's RAM; may queue the
			// start behind a preemption (answered with 409 otherwise).
			if _, err := s.startDevice(ctx, p, d, req.Preempt); err != nil {
				return nil, err
			}
		case *req.Power == model.PowerStopped && d.StartPendingSince != nil:
			if _, err := s.store.CancelStart(ctx, d.ID); err != nil {
				return nil, err
			}
		default:
			up.Power = req.Power
		}
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" || len(n) > 100 {
			return nil, model.Errf(model.CodeValidation, "name is required (max 100 characters)")
		}
		up.Name = &n
	}
	if req.TTLHours != nil {
		ttl := *req.TTLHours
		if ttl < 0 {
			return nil, model.Errf(model.CodeValidation, "ttl_hours must be >= 0")
		}
		owner, err := s.store.GetUser(ctx, d.OwnerID)
		if err != nil {
			return nil, err
		}
		if q := owner.Quota.MaxTTLHours; q > 0 && (ttl == 0 || ttl > q) && !p.IsAdmin() {
			return nil, model.Errf(model.CodeQuotaExceeded, "ttl_hours must be between 1 and %d (the owner's maximum), got %d", q, ttl)
		}
		// The TTL counts from creation (API.md): expires_at = created_at + ttl.
		var exp *time.Time
		if ttl > 0 {
			t := d.CreatedAt.Add(time.Duration(ttl) * time.Hour).UTC()
			exp = &t
		}
		up.TTLHours, up.ExpiresAt = &ttl, &exp
	}
	if req.Allowlist != nil {
		al, err := normalizeAllowlist(*req.Allowlist)
		if err != nil {
			return nil, err
		}
		up.Allowlist = &al
	}
	if err := s.store.UpdateDevice(ctx, d.ID, up); err != nil {
		return nil, err
	}
	if org.SetFolder || org.SetTags || org.SetPriority {
		if err := s.store.UpdateDeviceOrg(ctx, d.ID, org); err != nil {
			return nil, err
		}
		s.store.Audit(ctx, p.User.ID, "device.organize", d.ID, map[string]any{"folder": req.FolderID, "tags": req.Tags, "priority": req.Priority})
	}
	d, err = s.store.GetDevice(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	if req.Power != nil {
		s.pushDevice(d)
		s.store.Audit(ctx, p.User.ID, "device.power", d.ID, map[string]any{"power": *req.Power, "pending": d.StartPendingSince != nil})
	}
	if req.Allowlist != nil {
		s.SyncGateway(ctx)
	}
	return s.callerView(ctx, p, d, role, s.publishDevice(ctx, d)), nil
}

// ResetDevicePassword gives the device a new random password. The node's
// agent applies it to the running device (user password and remote access
// services); until it reports success the view's password_reset.pending is
// true. The new password is shown right away.
func (s *Service) ResetDevicePassword(ctx context.Context, p Principal, id string) (*DeviceView, error) {
	d, role, err := s.AuthorizeDevice(ctx, p, id, RoleManager)
	if err != nil {
		return nil, err
	}
	if d.Deleting {
		return nil, model.Errf(model.CodeConflict, "device is being deleted")
	}
	if !hasCredentials(d) {
		return nil, model.Errf(model.CodeValidation, "%s devices have no password", d.TemplateName)
	}
	if err := s.checkNotMoving(ctx, d); err != nil {
		return nil, err
	}
	if !s.passwordResetSupported(ctx, d) {
		return nil, model.Errf(model.CodeConflict, "the %s driver on this device's node cannot change passwords of existing devices (it needs a newer tb-agent)", d.Driver)
	}
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	password, err := secrets.Password(st.PasswordLength)
	if err != nil {
		return nil, err
	}
	pwEnc, err := s.box.Encrypt(password)
	if err != nil {
		return nil, err
	}
	if err := s.store.ResetPassword(ctx, d.ID, pwEnc); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.Errf(model.CodeConflict, "device is being deleted")
		}
		return nil, err
	}
	if d, err = s.store.GetDevice(ctx, d.ID); err != nil {
		return nil, err
	}
	s.pushDevice(d)
	s.store.Audit(ctx, p.User.ID, "device.password_reset", d.ID, map[string]any{"hostname": d.Hostname})
	return s.callerView(ctx, p, d, role, s.publishDevice(ctx, d)), nil
}

// hasCredentials reports whether any service of the device uses the
// device's user and password.
func hasCredentials(d *store.Device) bool {
	for _, svc := range d.Services {
		if model.CredentialService(d.TemplateFamily, svc.Name) {
			return true
		}
	}
	return false
}

// passwordResetSupported reports whether the device's driver on its node can
// change passwords of existing devices.
func (s *Service) passwordResetSupported(ctx context.Context, d *store.Device) bool {
	if d.NodeID == "" {
		return false
	}
	n, err := s.store.GetNode(ctx, d.NodeID)
	if err != nil {
		return false
	}
	return driverResets(parseCaps(n.Capabilities), d.Driver)
}

func driverResets(c model.NodeCapabilities, drv string) bool {
	for _, di := range c.Drivers {
		if di.Name == drv {
			return di.PasswordReset
		}
	}
	return false
}

// DeleteDevice starts deleting a device.
func (s *Service) DeleteDevice(ctx context.Context, p Principal, id string) error {
	d, err := s.GetDevice(ctx, p, id)
	if err != nil {
		return err
	}
	rcpt := s.deviceRecipients(ctx, d)
	if err := s.deleteDevice(ctx, d); err != nil {
		return err
	}
	s.store.Audit(ctx, p.User.ID, "device.delete", d.ID, map[string]any{"hostname": d.Hostname})
	s.emitDeviceTo(ctx, rcpt, notify.DeviceDeleted, d, notify.SeverityInfo, d.Name+" deleted",
		fmt.Sprintf("The device %s (%s) was deleted by %s.", d.Name, d.Hostname, p.User.Username), nil)
	return nil
}

func (s *Service) deleteDevice(ctx context.Context, d *store.Device) error {
	s.cancelMoveForDelete(ctx, d)
	// A device on a node that never enrolled can't exist anywhere: drop it now.
	if d.NodeID == "" {
		return s.removeDevice(ctx, d)
	}
	n, err := s.store.GetNode(ctx, d.NodeID)
	if err == nil && !n.Enrolled && n.AgentVersion == "" {
		return s.removeDevice(ctx, d)
	}
	if err := s.store.MarkDeleting(ctx, d.ID); err != nil {
		return err
	}
	if err := s.store.RevokeDeviceArtifactTokens(ctx, d.ID, ""); err != nil {
		s.log.Warn("revoke artifact tokens", "device", d.ID, "err", err)
	}
	s.link.Send(d.NodeID, &agentv1.DashboardMessage{Msg: &agentv1.DashboardMessage_DeleteDevice{DeleteDevice: &agentv1.DeleteDevice{DeviceId: d.ID}}})
	s.SyncGateway(ctx)
	if d2, err := s.store.GetDevice(ctx, d.ID); err == nil {
		s.publishDevice(ctx, d2)
	}
	return nil
}

// removeDevice deletes the row (freeing ports and lease) and notifies clients.
func (s *Service) removeDevice(ctx context.Context, d *store.Device) error {
	s.deviceArtifactsGone(ctx, d)
	shares, _ := s.store.ListDeviceShares(ctx, d.ID) // deleted with the device
	if err := s.store.DeleteDevice(ctx, d.ID); err != nil {
		return err
	}
	s.events.Publish("device_deleted", map[string]string{"id": d.ID}, d.OwnerID, false)
	for _, sh := range shares {
		if !sh.UserIsAdmin {
			s.events.PublishTo("device_deleted", map[string]string{"id": d.ID}, sh.UserID)
		}
	}
	s.SyncGateway(ctx)
	s.log.Info("device removed", "device", d.ID, "hostname", d.Hostname)
	return nil
}

// pushDevice sends the device's desired state to its node (if connected).
func (s *Service) pushDevice(d *store.Device) {
	if d.NodeID == "" {
		return
	}
	spec, err := s.spec(d)
	if err != nil {
		s.log.Error("build device spec", "device", d.ID, "err", err)
		return
	}
	s.link.Send(d.NodeID, &agentv1.DashboardMessage{Msg: &agentv1.DashboardMessage_ApplyDevice{ApplyDevice: &agentv1.ApplyDevice{Device: spec}}})
}

// baseSpec builds the agent DeviceSpec for a device without artifact
// transfers (see specForNode).
func (s *Service) baseSpec(d *store.Device) (*agentv1.DeviceSpec, error) {
	var ts templateSnapshot
	if err := json.Unmarshal(d.TemplateSpec, &ts); err != nil {
		return nil, fmt.Errorf("template snapshot: %w", err)
	}
	password, err := s.box.Decrypt(d.PasswordEnc)
	if err != nil {
		return nil, err
	}
	key, err := s.box.Decrypt(d.LicenseKeyEnc)
	if err != nil {
		return nil, err
	}
	spec := &agentv1.DeviceSpec{
		DeviceId: d.ID,
		Hostname: d.Hostname,
		Driver:   d.Driver,
		Template: &agentv1.TemplateSpec{
			Id: ts.ID, Version: ts.Version, Family: ts.Family, GuestProfile: ts.GuestProfile,
			Readiness: ts.Readiness, DefaultUser: ts.DefaultUser,
			Image:  &agentv1.ImageSpec{Url: ts.Image.URL, Format: ts.Image.Format, Sha256: ts.Image.SHA256},
			Params: ts.Params,
		},
		Resources: &agentv1.Resources{
			Vcpus: int32(d.Res.VCPUs), CpuCapPercent: int32(d.Res.CPUCapPercent),
			RamMb: d.Res.RAMMB, StorageGb: d.Res.StorageGB,
		},
		NetworkPolicy:     d.NetworkPolicy,
		SshAuthorizedKeys: d.SSHKeys,
		AdbAuthorizedKeys: d.ADBKeys,
		Params:            d.Params,
		Revision:          d.Revision,
		PasswordRevision:  d.PasswordRevision,
		Power:             agentv1.PowerState_POWER_STATE_RUNNING,
		License:           &agentv1.LicenseSpec{Mode: agentv1.LicenseMode_LICENSE_MODE_NONE},
	}
	if d.Power == model.PowerStopped {
		spec.Power = agentv1.PowerState_POWER_STATE_STOPPED
	}
	if d.GPU {
		spec.Resources.Gpus = 1
	}
	switch d.LicenseMode {
	case "user_key":
		spec.License = &agentv1.LicenseSpec{Mode: agentv1.LicenseMode_LICENSE_MODE_USER_KEY, UserKey: key}
	case "pool":
		spec.License = &agentv1.LicenseSpec{Mode: agentv1.LicenseMode_LICENSE_MODE_POOL, Pool: d.LicensePool}
	}
	for _, svc := range d.Services {
		ss := &agentv1.ServiceSpec{Name: svc.Name, InternalPort: int32(svc.InternalPort), PublicPort: int32(svc.PublicPort)}
		if model.CredentialService(d.TemplateFamily, svc.Name) {
			ss.Username, ss.Password = d.Username, password
		}
		spec.Services = append(spec.Services, ss)
	}
	return spec, nil
}
