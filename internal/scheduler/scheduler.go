// Package scheduler implements quota checks, node capacity accounting and
// node/driver selection (DESIGN.md §8, §9, §14). It is pure: callers pass in
// snapshots of nodes and devices.
package scheduler

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/finn-freitag/tossbox/internal/model"
)

// DriverCaps is the scheduler's view of one driver on a node.
type DriverCaps struct {
	Families   []string
	Services   []string
	FixedSlots int // > 0: count-based driver (orchard, usb-phone)
	Healthy    bool
	Message    string // health detail from the agent
	// NetworkPolicies the driver enforces; empty = internet only (old agents).
	NetworkPolicies []string
	GPUMode         string   // "" = no GPU
	GPUSlots        int      // -1 = shared, otherwise devices with a GPU at once
	GPUFamilies     []string // families that can use the GPU; empty = all
	Backends        []string
	// BackupArtifacts: devices can be restored from backup artifacts
	// (restore into new devices, moves).
	BackupArtifacts bool
	// ImageCapture: templates from captured images (artifact: images).
	ImageCapture bool
}

// OffersBackend reports whether the driver can run backend ("" = any, and
// drivers that report no backends have no choice to make).
func (c DriverCaps) OffersBackend(backend string) bool {
	return backend == "" || len(c.Backends) == 0 || slices.Contains(c.Backends, backend)
}

// DeviceLoad is a device already placed on a node.
type DeviceLoad struct {
	// ID, Name and OwnerID identify the device (preemption candidates).
	ID      string
	Name    string
	OwnerID string
	Driver  string
	Res     model.Resources
	// Stopped devices don't count for RAM and CPU (only for storage);
	// they only need capacity when they are started.
	Stopped     bool
	LicensePool string // pool lease, if any
	GPU         bool
	// Priority is the effective priority (preemption order).
	Priority model.Priority
	// PowerChangedAt is when the device was last started or stopped.
	PowerChangedAt time.Time
	// Locked devices can't be stopped by preemption (being deleted, moved).
	Locked bool
}

// Limits from the node config (0 = host total / 100%).
type Limits struct {
	RAMMB      int64
	CPUPercent int
	StorageGB  int64
}

// Node is a snapshot of a node.
type Node struct {
	ID            string
	Name          string
	Online        bool
	Arch          string
	OS            string // host OS as reported by the agent (linux, darwin, windows); "" = unknown
	HostCores     int
	HostRAMMB     int64
	HostStorageGB int64
	Limits        Limits
	Drivers       map[string]DriverCaps
	LicensePools  map[string]int // pool -> total keys
	StorageUsedGB int64          // actual usage reported by the agent
	Devices       []DeviceLoad
	LocalImages   []string // images for local:<name> template images
	// Draining: no new devices are placed on the node.
	Draining bool
	// RAMOvercommit is the node's own RAM overcommit ratio; 0 = the
	// global settings decide, 1 = no overcommit whatever the settings say.
	RAMOvercommit float64
}

// CPUPercent returns the share of node CPU a device accounts for: its cap if
// set, otherwise vcpus / host cores.
func CPUPercent(r model.Resources, hostCores int) float64 {
	if r.CPUCapPercent > 0 {
		return float64(r.CPUCapPercent)
	}
	if hostCores <= 0 {
		hostCores = 1
	}
	return float64(r.VCPUs) * 100 / float64(hostCores)
}

// Capacity is the effective capacity of a node (limits x overcommit ratios).
type Capacity struct {
	RAMMB      int64   // 0 = unknown/unlimited
	CPUPercent float64 // of host CPU
	StorageGB  int64   // 0 = unlimited
	VCPUs      int
}

// Capacity computes the effective capacity under the given settings.
func (n *Node) Capacity(s model.Settings) Capacity {
	ram := n.Limits.RAMMB
	if ram <= 0 {
		ram = n.HostRAMMB
	}
	cpu := float64(n.Limits.CPUPercent)
	if cpu <= 0 {
		cpu = 100
	}
	vcpus := n.HostCores
	if r := n.RAMRatio(s); r > 1 {
		ram = int64(float64(ram) * r)
	}
	if s.OvercommitCPU && s.CPUOvercommitRatio > 1 {
		cpu *= s.CPUOvercommitRatio
		vcpus = int(float64(vcpus) * s.CPUOvercommitRatio)
	}
	st := n.Limits.StorageGB
	if st <= 0 {
		st = n.HostStorageGB
	}
	return Capacity{RAMMB: ram, CPUPercent: cpu, StorageGB: st, VCPUs: vcpus}
}

// RAMRatio is the RAM overcommit ratio in effect on the node: its own if
// set, else the global one (if enabled), else 1.
func (n *Node) RAMRatio(s model.Settings) float64 {
	switch {
	case n.RAMOvercommit > 0:
		return n.RAMOvercommit
	case s.OvercommitRAM && s.RAMOvercommitRatio > 1:
		return s.RAMOvercommitRatio
	}
	return 1
}

// Allocation is what devices on a node account for.
type Allocation struct {
	VCPUs      int
	CPUPercent float64
	RAMMB      int64
	StorageGB  int64
	Devices    int
	// StoppedRAMMB is the RAM of stopped devices (not part of RAMMB).
	StoppedRAMMB int64
	PerDriver    map[string]int
	Pools        map[string]int
}

// Allocated sums the reservations of the node's devices. Devices of
// count-based drivers don't consume resources. Stopped devices don't count
// for CPU and RAM (they are checked when started); storage is always kept.
func (n *Node) Allocated(s model.Settings) Allocation {
	a := Allocation{PerDriver: map[string]int{}, Pools: map[string]int{}}
	for _, d := range n.Devices {
		a.Devices++
		a.PerDriver[d.Driver]++
		if d.LicensePool != "" {
			a.Pools[d.LicensePool]++
		}
		if n.Drivers[d.Driver].FixedSlots > 0 {
			continue
		}
		a.StorageGB += d.Res.StorageGB
		if d.Stopped {
			a.StoppedRAMMB += d.Res.RAMMB
			continue
		}
		a.VCPUs += d.Res.VCPUs
		a.CPUPercent += CPUPercent(d.Res, n.HostCores)
		a.RAMMB += d.Res.RAMMB
	}
	return a
}

// Free is the remaining capacity of a node.
type Free struct {
	VCPUs      int     `json:"vcpus"`
	CPUPercent float64 `json:"cpu_percent"`
	RAMMB      int64   `json:"ram_mb"`
	StorageGB  int64   `json:"storage_gb"`
}

// Free computes the remaining capacity (never negative).
func (n *Node) Free(s model.Settings) Free {
	c, a := n.Capacity(s), n.Allocated(s)
	storageUsed := a.StorageGB
	if s.StorageAccounting == "actual" {
		storageUsed = n.StorageUsedGB
	}
	return Free{
		VCPUs:      max(0, c.VCPUs-a.VCPUs),
		CPUPercent: max(0, c.CPUPercent-a.CPUPercent),
		RAMMB:      max(0, c.RAMMB-a.RAMMB),
		StorageGB:  max(0, c.StorageGB-storageUsed),
	}
}

// FreeSlots returns free slots per count-based driver.
func (n *Node) FreeSlots(s model.Settings) map[string]int {
	out := map[string]int{}
	a := n.Allocated(s)
	for name, d := range n.Drivers {
		if d.FixedSlots > 0 {
			out[name] = max(0, d.FixedSlots-a.PerDriver[name])
		}
	}
	return out
}

// FreePool returns the number of free keys of a license pool on the node.
func (n *Node) FreePool(pool string, s model.Settings) int {
	return max(0, n.LicensePools[pool]-n.Allocated(s).Pools[pool])
}

// Request describes a device to place.
type Request struct {
	Family  string
	Arch    []string // template archs; empty = any
	Drivers []string // candidate drivers (template drivers ∩ allowed), or the one requested
	NodeID  string   // pinned node, optional
	Res     model.Resources
	// Services the device must get: every one must be offered by the driver.
	Services []string
	// WantServices are services chosen by default (the user named none):
	// the device gets those the driver offers, and it must get at least one
	// (or, if none is wanted, one of the template's remote-access services).
	// Services of the template the driver can't serve (e.g. vnc on Hyper-V)
	// therefore never prevent a placement.
	WantServices []string
	// Supported are the template's services (for the fallback of WantServices).
	Supported   []string
	LicensePool string
	// NetworkPolicy "" means internet.
	NetworkPolicy string
	GPU           bool
	// Images maps a driver to the template's image URL for it; local:<name>
	// images must exist on the node.
	Images map[string]string
	// Backend: the driver must offer this backend (e.g. android redroid).
	Backend string
	// ArchBackends overrides Backend on nodes of an architecture that has an
	// arch variant (the variant's params may select another backend).
	ArchBackends map[string]string
	// NeedBackupArtifacts / NeedImageCapture: required driver features
	// (device restored from an artifact / created from an artifact image).
	NeedBackupArtifacts bool
	NeedImageCapture    bool
	// Stopped: the device is created stopped (or moved while stopped); it
	// needs no RAM and CPU until it is started.
	Stopped bool
	// ExcludeNodes are never picked (e.g. the source node of a move).
	ExcludeNodes []string
	// ArchImages are the template's arch variants: node architecture ->
	// driver -> image URL. On nodes of such an architecture they replace
	// Images, and only their drivers are candidates.
	ArchImages map[string]map[string]string
}

// imagesFor returns the images for a node architecture and whether the
// template runs there at all (see catalog.Template.ForArch). variant is
// true if an arch variant applies, which then limits the drivers.
func (r *Request) imagesFor(arch string) (images map[string]string, variant, ok bool) {
	if arch != "" {
		if imgs, found := r.ArchImages[arch]; found {
			return imgs, true, true
		}
	}
	if arch == "" || len(r.Arch) == 0 || model.Allows(r.Arch, arch) {
		return r.Images, false, true
	}
	return nil, false, false
}

// archList is the template's architectures for messages.
func (r *Request) archList() string {
	l := slices.Clone(r.Arch)
	for a := range r.ArchImages {
		if !slices.Contains(l, a) {
			l = append(l, a)
		}
	}
	sort.Strings(l)
	return strings.Join(l, ", ")
}

// Placement is the scheduler's decision.
type Placement struct {
	NodeID string
	Driver string
}

// Pick chooses a node and driver. Among eligible nodes it prefers the one
// with the most free RAM relative to its capacity (least loaded); count-based
// drivers prefer the node with the most free slots.
func Pick(nodes []Node, req Request, s model.Settings) (Placement, error) {
	type cand struct {
		p     Placement
		score float64
	}
	var cands []cand
	var reasons []string
	for i := range nodes {
		n := &nodes[i]
		if req.NodeID != "" && n.ID != req.NodeID {
			continue
		}
		if slices.Contains(req.ExcludeNodes, n.ID) {
			continue
		}
		if n.Draining {
			reasons = append(reasons, n.Name+": draining")
			continue
		}
		if !n.Online {
			reasons = append(reasons, n.Name+": offline")
			continue
		}
		images, variant, archOK := req.imagesFor(n.Arch)
		if !archOK {
			reasons = append(reasons, fmt.Sprintf("%s: architecture %s not supported by template (supported: %s)", n.Name, n.Arch, req.archList()))
			continue
		}
		nreq := req
		nreq.Images = images
		if b, ok := req.ArchBackends[n.Arch]; ok && variant {
			nreq.Backend = b
		}
		for _, drv := range req.Drivers {
			caps, ok := n.Drivers[drv]
			if !ok {
				continue
			}
			if _, has := images[drv]; variant && !has {
				reasons = append(reasons, fmt.Sprintf("%s/%s: template has no %s image for this driver", n.Name, drv, n.Arch))
				continue
			}
			if why := fits(n, drv, caps, nreq, s); why != "" {
				reasons = append(reasons, n.Name+"/"+drv+": "+why)
				continue
			}
			var score float64
			if caps.FixedSlots > 0 {
				score = float64(n.FreeSlots(s)[drv]) / float64(caps.FixedSlots)
			} else if c := n.Capacity(s); c.RAMMB > 0 {
				score = float64(n.Free(s).RAMMB) / float64(c.RAMMB)
			}
			cands = append(cands, cand{Placement{n.ID, drv}, score})
		}
	}
	if len(cands) == 0 {
		msg := "no node can host this device"
		if req.NodeID != "" && len(reasons) == 0 {
			msg = "the selected node doesn't offer a compatible driver"
		}
		if len(reasons) > 0 {
			msg += ": " + strings.Join(reasons, "; ")
		}
		return Placement{}, model.Errf(model.CodeNoCapacity, "%s", msg)
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	return cands[0].p, nil
}

// Fit reports why a device described by req can't run on node n with
// driver drv ("" = it fits). It ignores the node's online/draining state.
func Fit(n Node, drv string, req Request, s model.Settings) string {
	caps, ok := n.Drivers[drv]
	if !ok {
		return "driver " + drv + " not available"
	}
	images, variant, archOK := req.imagesFor(n.Arch)
	if !archOK {
		return fmt.Sprintf("architecture %s not supported", n.Arch)
	}
	if _, has := images[drv]; variant && !has {
		return fmt.Sprintf("template has no %s image for this driver", n.Arch)
	}
	req.Images = images
	if b, ok := req.ArchBackends[n.Arch]; ok && variant {
		req.Backend = b
	}
	return fits(&n, drv, caps, req, s)
}

func fits(n *Node, drv string, caps DriverCaps, req Request, s model.Settings) string {
	if !caps.Healthy {
		if caps.Message != "" {
			return "driver unhealthy: " + caps.Message
		}
		return "driver unhealthy"
	}
	if req.Family != "" && len(caps.Families) > 0 && !model.Allows(caps.Families, req.Family) {
		return fmt.Sprintf("family %s not supported (supported: %s)", req.Family, strings.Join(caps.Families, ", "))
	}
	if req.NeedBackupArtifacts && !caps.BackupArtifacts {
		return "driver can't restore devices from off-node backups (needs a newer tb-agent)"
	}
	if req.NeedImageCapture && !caps.ImageCapture {
		return "driver can't use captured template images (needs a newer tb-agent)"
	}
	if !caps.OffersBackend(req.Backend) {
		return fmt.Sprintf("backend %s not available (available: %s)", req.Backend, strings.Join(caps.Backends, ", "))
	}
	if req.Backend == "emulator" && n.Arch == "arm64" && n.OS != "" && n.OS != "darwin" {
		// Google ships no arm64 emulator for Linux; the arm64 variants are
		// for Apple silicon nodes (the agent reports the backend unhealthy
		// elsewhere, this keeps the dashboard from relying on that).
		return "the android emulator on arm64 needs a macOS node"
	}
	if len(req.Services) == 0 && len(req.WantServices) > 0 && len(EffectiveServices(caps, req.WantServices, req.Supported)) == 0 {
		return fmt.Sprintf("none of the services %s is supported (supported: %s)", strings.Join(req.WantServices, ", "), listOrNone(caps.Services))
	}
	for _, svc := range req.Services {
		if !model.Allows(caps.Services, svc) || len(caps.Services) == 0 {
			return fmt.Sprintf("service %s not supported (supported: %s)", svc, listOrNone(caps.Services))
		}
	}
	if p := req.NetworkPolicy; p != "" && p != model.NetworkInternet && !slices.Contains(caps.NetworkPolicies, p) {
		return fmt.Sprintf("network policy %s not supported (supported: %s)", p, listOrNone(append([]string{model.NetworkInternet}, without(caps.NetworkPolicies, model.NetworkInternet)...)))
	}
	if name, ok := strings.CutPrefix(req.Images[drv], "local:"); ok && !slices.Contains(n.LocalImages, name) {
		return "image " + name + " is not on this node (build it with Packer, see tb-templates/packer)"
	}
	if req.GPU {
		if caps.GPUMode == "" {
			return "no GPU offered by this driver"
		}
		if req.Family != "" && len(caps.GPUFamilies) > 0 && !slices.Contains(caps.GPUFamilies, req.Family) {
			return fmt.Sprintf("the GPU (%s) can't be used by %s guests (only: %s)", caps.GPUMode, req.Family, strings.Join(caps.GPUFamilies, ", "))
		}
		if caps.GPUSlots > 0 {
			// SR-IOV virtual functions are one pool per node, shared by
			// all drivers that hand them out.
			used := 0
			for _, d := range n.Devices {
				if !d.GPU {
					continue
				}
				if d.Driver == drv || (caps.GPUMode == "sriov" && n.Drivers[d.Driver].GPUMode == "sriov") {
					used++
				}
			}
			if used >= caps.GPUSlots {
				return fmt.Sprintf("no free GPU: all %d %s slots in use", caps.GPUSlots, caps.GPUMode)
			}
		}
	}
	if req.LicensePool != "" && n.FreePool(req.LicensePool, s) < 1 {
		return fmt.Sprintf("no free key in license pool %s (%d keys, all in use)", req.LicensePool, n.LicensePools[req.LicensePool])
	}
	if caps.FixedSlots > 0 {
		if n.FreeSlots(s)[drv] < 1 {
			return fmt.Sprintf("no free slot (all %d in use)", caps.FixedSlots)
		}
		return ""
	}
	if !req.Stopped {
		if why := FitRunning(n, req.Res, s); why != "" {
			return why
		}
	} else if n.HostCores > 0 && req.Res.VCPUs > n.HostCores {
		return fmt.Sprintf("%d vCPUs requested, but the node has only %d cores", req.Res.VCPUs, n.HostCores)
	}
	c, free := n.Capacity(s), n.Free(s)
	if c.StorageGB > 0 && req.Res.StorageGB > free.StorageGB {
		return fmt.Sprintf("not enough storage: %d GB requested, %d GB free of %d GB", req.Res.StorageGB, max(free.StorageGB, 0), c.StorageGB)
	}
	return ""
}

// FitRunning reports why a running device of the given size doesn't fit on
// the node's remaining RAM and CPU ("" = it fits). The device itself must
// not be counted as running.
func FitRunning(n *Node, res model.Resources, s model.Settings) string {
	c, free := n.Capacity(s), n.Free(s)
	if c.RAMMB > 0 && res.RAMMB > free.RAMMB {
		return fmt.Sprintf("not enough RAM: %d MB requested, %d MB free of %d MB", res.RAMMB, max(free.RAMMB, 0), c.RAMMB)
	}
	if want := CPUPercent(res, n.HostCores); want > free.CPUPercent+1e-9 {
		return fmt.Sprintf("not enough CPU: %.0f%% of the node requested, %.0f%% free of %.0f%%", want, max(free.CPUPercent, 0), c.CPUPercent)
	}
	if n.HostCores > 0 && res.VCPUs > n.HostCores {
		return fmt.Sprintf("%d vCPUs requested, but the node has only %d cores", res.VCPUs, n.HostCores)
	}
	return ""
}

// EffectiveServices are the services a device with default services gets on
// a driver: the wanted ones the driver offers; if none, the template's
// remote-access services (ssh, rdp, vnc), then adb, the driver offers. A
// driver that reports no services (old agent) keeps the wanted list.
func EffectiveServices(caps DriverCaps, want, supported []string) []string {
	if len(caps.Services) == 0 {
		return want
	}
	var out []string
	for _, svc := range want {
		if model.Allows(caps.Services, svc) {
			out = append(out, svc)
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, group := range [][]string{{"ssh", "rdp", "vnc"}, {"adb"}} {
		for _, svc := range group {
			if slices.Contains(supported, svc) && model.Allows(caps.Services, svc) {
				out = append(out, svc)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func listOrNone(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, ", ")
}

func without(l []string, x string) []string {
	var out []string
	for _, v := range l {
		if v != x {
			out = append(out, v)
		}
	}
	return out
}

// QuotaRequest is what a new device adds to a user's usage.
type QuotaRequest struct {
	// Start: an existing device is started; only the running quotas (vCPUs
	// and RAM) are checked.
	Start bool
	// Stopped: the device is created stopped (it adds no vCPUs and RAM).
	Stopped  bool
	Res      model.Resources
	Phone    bool
	GPU      bool
	TTLHours int
}

// CheckQuota verifies that a user may create one more device.
func CheckQuota(q model.Quota, u model.Usage, r QuotaRequest) error {
	over := func(what, unit string, used, add, limit int64) error {
		if limit > 0 && used+add > limit {
			return model.Errf(model.CodeQuotaExceeded, "quota exceeded for %s: %d%s requested, %d%s of your %d%s already used (%d%s left)",
				what, add, unit, used, unit, limit, unit, max(limit-used, 0), unit)
		}
		return nil
	}
	addV, addR := int64(r.Res.VCPUs), r.Res.RAMMB
	if r.Stopped {
		addV, addR = 0, 0
	}
	vcpus := over("vCPUs", "", int64(u.VCPUs), addV, int64(q.MaxVCPUs))
	ram := over("RAM", " MB", u.RAMMB, addR, q.MaxRAMMB)
	if r.Start {
		return firstErr([]error{vcpus, ram})
	}
	checks := []error{
		over("machines", "", int64(u.Machines), 1, int64(q.MaxMachines)), vcpus, ram,
		over("storage", " GB", u.StorageGB, r.Res.StorageGB, q.MaxStorageGB),
	}
	if r.Phone {
		checks = append(checks, over("phones", "", int64(u.Phones), 1, int64(q.MaxPhones)))
	}
	if r.GPU {
		checks = append(checks, over("devices with GPU", "", int64(u.GPUs), 1, int64(q.MaxGPUs)))
	}
	if err := firstErr(checks); err != nil {
		return err
	}
	if q.MaxTTLHours > 0 && (r.TTLHours == 0 || r.TTLHours > q.MaxTTLHours) {
		return model.Errf(model.CodeQuotaExceeded, "ttl_hours must be between 1 and %d (your maximum), got %d", q.MaxTTLHours, r.TTLHours)
	}
	return nil
}

func firstErr(l []error) error {
	for _, err := range l {
		if err != nil {
			return err
		}
	}
	return nil
}
