package core

import (
	"context"
	"strings"

	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/scheduler"
	"github.com/finn-freitag/tossbox/internal/store"
)

// Resize apply modes.
const (
	ResizeAuto        = "auto"         // live if the driver can, otherwise 409 while running
	ResizeNextRestart = "next_restart" // accept; the node applies it at the next stop
	ResizeRestart     = "restart"      // stop the device, apply, start it again
)

// ResizeRequest is the body of POST /api/devices/{id}/resize. Omitted
// fields keep their value.
type ResizeRequest struct {
	VCPUs         *int   `json:"vcpus"`
	RAMMB         *int64 `json:"ram_mb"`
	StorageGB     *int64 `json:"storage_gb"`
	CPUCapPercent *int   `json:"cpu_cap_percent"`
	// Apply: auto (default), next_restart or restart.
	Apply string `json:"apply"`
	// Preempt: stop running devices with a lower priority if the node
	// lacks the RAM for the new size (see 409 no_capacity). A live resize
	// may report a transient error until they have shut down.
	Preempt bool `json:"preempt"`
}

// ResizeView is the resize state of a device (part of DeviceView).
type ResizeView struct {
	// Capabilities of the device's driver on its node.
	Capabilities model.ResizeCapabilities `json:"capabilities"`
	// Applied: what the device has right now (nil = not reported).
	Applied *model.Resources `json:"applied"`
	// Pending: the requested resources are applied at the next stop.
	Pending bool `json:"pending"`
	// RestartPending: the dashboard restarts the device to apply them.
	RestartPending bool   `json:"restart_pending"`
	Error          string `json:"error,omitempty"`
}

func resizeView(d *store.Device, caps model.ResizeCapabilities) ResizeView {
	return ResizeView{Capabilities: caps, Applied: d.AppliedRes, Pending: d.ResourcesPending, RestartPending: d.RestartPending, Error: d.ResizeError}
}

// ResizeDevice changes the resources of an existing device. Checks:
// template minimums, storage only grows, the owner's quota, the node's
// capacity (scheduler fit without the device itself) and what the driver
// can change (live or only while stopped).
func (s *Service) ResizeDevice(ctx context.Context, p Principal, id string, req ResizeRequest) (*DeviceView, error) {
	// Owner and admins only; the device's owner's quota applies either way.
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
	if req.Apply == "" {
		req.Apply = ResizeAuto
	}
	if req.Apply != ResizeAuto && req.Apply != ResizeNextRestart && req.Apply != ResizeRestart {
		return nil, model.Errf(model.CodeValidation, "apply must be auto, next_restart or restart")
	}
	nr := d.Res
	if req.VCPUs != nil {
		nr.VCPUs = *req.VCPUs
	}
	if req.RAMMB != nil {
		nr.RAMMB = *req.RAMMB
	}
	if req.StorageGB != nil {
		nr.StorageGB = *req.StorageGB
	}
	if req.CPUCapPercent != nil {
		nr.CPUCapPercent = *req.CPUCapPercent
	}
	if nr == d.Res {
		return s.view(ctx, d), nil
	}
	cpuRAM := nr.VCPUs != d.Res.VCPUs || nr.RAMMB != d.Res.RAMMB || nr.CPUCapPercent != d.Res.CPUCapPercent
	disk := nr.StorageGB != d.Res.StorageGB
	if nr.StorageGB < d.Res.StorageGB {
		return nil, model.Errf(model.CodeValidation, "storage can only grow (now %d GB, requested %d GB)", d.Res.StorageGB, nr.StorageGB)
	}
	if nr.VCPUs < 1 || nr.RAMMB < 128 {
		return nil, model.Errf(model.CodeValidation, "at least 1 vCPU and 128 MB RAM")
	}
	if nr.CPUCapPercent < 0 || nr.CPUCapPercent > 100 {
		return nil, model.Errf(model.CodeValidation, "cpu_cap_percent must be between 0 and 100, got %d", nr.CPUCapPercent)
	}
	if tpl, _, err := s.resolveTemplate(ctx, Principal{User: &store.User{Role: model.RoleAdmin}}, d.TemplateID); err == nil {
		m := tpl.MinResources
		if nr.VCPUs < m.VCPUs || nr.RAMMB < m.RAMMB || nr.StorageGB < m.StorageGB {
			return nil, model.Errf(model.CodeValidation, "resources below the minimum of template %s: %d vCPU, %d MB RAM, %d GB storage",
				tpl.Name, m.VCPUs, m.RAMMB, m.StorageGB)
		}
	}

	n, err := s.store.GetNode(ctx, d.NodeID)
	if err != nil {
		return nil, model.Errf(model.CodeConflict, "the device has no node")
	}
	di := driverInfo(parseCaps(n.Capabilities), d.Driver)
	if di.FixedSlots > 0 {
		return nil, model.Errf(model.CodeConflict, "%s devices have fixed resources", d.Driver)
	}
	rc := di.Resize
	if cpuRAM && !rc.CPURAM {
		return nil, model.Errf(model.CodeConflict, "the %s driver on this device's node can't change CPU or RAM of existing devices (it may need a newer tb-agent)", d.Driver)
	}
	if disk && !rc.Disk {
		return nil, model.Errf(model.CodeConflict, "the %s driver on this device's node can't grow the disk of existing devices (it may need a newer tb-agent)", d.Driver)
	}
	running := d.Power == model.PowerRunning
	var notLive []string
	if running && cpuRAM && !rc.CPURAMLive {
		notLive = append(notLive, "CPU/RAM")
	}
	if running && disk && !rc.DiskLive {
		notLive = append(notLive, "the disk size")
	}
	restart := false
	if len(notLive) > 0 {
		switch req.Apply {
		case ResizeAuto:
			return nil, model.Errf(model.CodeConflict, "the %s driver can't change %s while the device is running: stop it first, apply the change at the next restart (apply=next_restart) or restart it now (apply=restart)",
				d.Driver, strings.Join(notLive, " and "))
		case ResizeRestart:
			restart = true
		}
	}

	s.createMu.Lock()
	defer s.createMu.Unlock()
	owner, err := s.store.GetUser(ctx, d.OwnerID)
	if err != nil {
		return nil, err
	}
	usage, err := s.Usage(ctx, d.OwnerID)
	if err != nil {
		return nil, err
	}
	// The device itself is replaced, not added. Stopped devices add no
	// vCPUs and RAM to the quota (see usageOf).
	usage.Machines--
	if d.Reserving() {
		usage.VCPUs -= d.Res.VCPUs
		usage.RAMMB -= d.Res.RAMMB
	}
	usage.StorageGB -= d.Res.StorageGB
	if err := scheduler.CheckQuota(owner.Quota, usage, scheduler.QuotaRequest{Res: nr, Stopped: !d.Reserving(), TTLHours: max(d.TTLHours, 1)}); err != nil {
		if e := model.AsError(err); !strings.Contains(e.Msg, "ttl_hours") {
			return nil, err
		}
	}
	victims, why, err := s.fitsOnOwnNode(ctx, p, d, nr)
	if err != nil {
		return nil, err
	}
	if why != "" {
		msg := "the node " + n.Name + " can't fit the new size: " + why
		if len(victims) == 0 {
			return nil, model.Errf(model.CodeNoCapacity, "%s", msg)
		}
		if !req.Preempt {
			return nil, s.preemptionError(ctx, msg, d.NodeID, victims, true)
		}
		s.stopPreempted(ctx, p.User.ID, victims, "stopped to make room for resizing "+d.Name)
	}
	if err := s.store.UpdateResources(ctx, d.ID, nr, restart); err != nil {
		return nil, notFoundAsDeleting(err)
	}
	s.store.Audit(ctx, p.User.ID, "device.resize", d.ID, map[string]any{"hostname": d.Hostname, "resources": nr, "apply": req.Apply})
	if d, err = s.store.GetDevice(ctx, d.ID); err != nil {
		return nil, err
	}
	s.pushDevice(d)
	return s.publishDevice(ctx, d), nil
}

// fitsOnOwnNode re-runs the scheduler's capacity check for new resources
// of a device on its node, without counting the device itself. If they
// don't fit, it returns why and the devices the caller could stop to make
// room (none if that wouldn't help). A stopped device needs no RAM and CPU.
func (s *Service) fitsOnOwnNode(ctx context.Context, p Principal, d *store.Device, r model.Resources) (victims []scheduler.DeviceLoad, why string, err error) {
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return nil, "", err
	}
	snaps, _, err := s.nodeSnapshotsExcept(ctx, d.ID)
	if err != nil {
		return nil, "", err
	}
	for _, n := range snaps {
		if n.ID != d.NodeID {
			continue
		}
		check := func(m scheduler.Node) string {
			return scheduler.Fit(m, d.Driver, scheduler.Request{Res: r, Stopped: !d.Reserving()}, st)
		}
		if why = check(n); why == "" {
			return nil, "", nil
		}
		if v, _, ok := scheduler.PlanPreemption(n, s.preemptor(p, d.EffectivePriority(), st), check); ok {
			victims = v
		}
		return victims, why, nil
	}
	return nil, "node not found", nil
}
