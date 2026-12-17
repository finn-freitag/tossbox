package scheduler

import (
	"strings"
	"testing"

	"github.com/finn-freitag/tossbox/internal/model"
)

func homelab() Node {
	return Node{
		ID: "n1", Name: "homelab", Online: true, Arch: "x86_64", HostCores: 10,
		HostRAMMB: 65536, HostStorageGB: 1000,
		Limits: Limits{RAMMB: 16384, CPUPercent: 70, StorageGB: 300},
		Drivers: map[string]DriverCaps{
			"libvirt": {Families: []string{"linux", "windows"}, Services: []string{"ssh", "rdp", "vnc", "http", "https"}, Healthy: true},
		},
		LicensePools: map[string]int{"win": 1},
	}
}

func req(ram int64, cpu int, st int64) Request {
	return Request{Family: "windows", Drivers: []string{"libvirt"}, Res: model.Resources{VCPUs: 4, CPUCapPercent: cpu, RAMMB: ram, StorageGB: st}, Services: []string{"ssh", "rdp"}}
}

func TestPickExampleFromDesign(t *testing.T) {
	s := model.DefaultSettings()
	s.OvercommitCPU = false
	n := homelab()
	// windowsGitlabBuildMachine1: 8 GB RAM, 50% CPU, 150 GB storage fits.
	p, err := Pick([]Node{n}, req(8192, 50, 150), s)
	if err != nil || p.NodeID != "n1" || p.Driver != "libvirt" {
		t.Fatalf("got %v %v", p, err)
	}
	n.Devices = append(n.Devices, DeviceLoad{Driver: "libvirt", Res: model.Resources{VCPUs: 4, CPUCapPercent: 50, RAMMB: 8192, StorageGB: 150}})
	// Second one: RAM would fit (16G cap), CPU 50+50 > 70 doesn't.
	if _, err := Pick([]Node{n}, req(8192, 50, 150), s); err == nil || !strings.Contains(err.Error(), "CPU") {
		t.Fatalf("want CPU error, got %v", err)
	}
	// With 20% CPU: storage 150+160 > 300 fails.
	if _, err := Pick([]Node{n}, req(4096, 20, 160), s); err == nil || !strings.Contains(err.Error(), "storage") {
		t.Fatalf("want storage error, got %v", err)
	}
	// RAM: 8192 + 9000 > 16384.
	if _, err := Pick([]Node{n}, req(9000, 10, 10), s); err == nil || !strings.Contains(err.Error(), "RAM") {
		t.Fatalf("want RAM error, got %v", err)
	}
}

func TestOvercommitAndStopped(t *testing.T) {
	s := model.DefaultSettings()
	n := homelab()
	n.Devices = []DeviceLoad{{Driver: "libvirt", Res: model.Resources{VCPUs: 2, RAMMB: 16384, StorageGB: 10}, Stopped: true}}
	if _, err := Pick([]Node{n}, req(1024, 10, 10), s); err != nil {
		t.Fatalf("stopped device must not count for RAM: %v", err)
	}
	if a := n.Allocated(s); a.RAMMB != 0 || a.StoppedRAMMB != 16384 || a.StorageGB != 10 {
		t.Fatalf("stopped device: RAM not counted, storage counted: %+v", a)
	}
	n.Devices[0].Stopped = false
	if _, err := Pick([]Node{n}, req(1024, 10, 10), s); err == nil {
		t.Fatal("running device fills the node")
	}
	s.OvercommitRAM, s.RAMOvercommitRatio = true, 1.5
	if _, err := Pick([]Node{n}, req(4096, 10, 10), s); err != nil {
		t.Fatalf("RAM overcommit should allow it: %v", err)
	}
	// A node's own ratio wins over the global setting, in both directions.
	n.RAMOvercommit = 1
	if _, err := Pick([]Node{n}, req(4096, 10, 10), s); err == nil {
		t.Fatal("node ratio 1 turns overcommit off")
	}
	n.RAMOvercommit = 2
	s.OvercommitRAM = false
	if _, err := Pick([]Node{n}, req(4096, 10, 10), s); err != nil {
		t.Fatalf("node ratio 2 allows it without the global setting: %v", err)
	}
	if c := n.Capacity(s); c.RAMMB != 32768 {
		t.Fatalf("capacity with node ratio: %d", c.RAMMB)
	}
	s = model.DefaultSettings()
	// CPU overcommit (default on, ratio 4): 70% * 4 = 280%.
	s = model.DefaultSettings()
	n.Devices = nil
	n.Limits.RAMMB = 0
	for i := 0; i < 5; i++ {
		n.Devices = append(n.Devices, DeviceLoad{Driver: "libvirt", Res: model.Resources{VCPUs: 1, CPUCapPercent: 50, RAMMB: 100}})
	}
	if _, err := Pick([]Node{n}, req(100, 30, 1), s); err != nil {
		t.Fatalf("cpu overcommit: %v", err)
	}
}

func TestServicesFamilyPoolsSlots(t *testing.T) {
	s := model.DefaultSettings()
	n := homelab()
	r := req(1024, 10, 10)
	r.Services = []string{"adb"}
	if _, err := Pick([]Node{n}, r, s); err == nil {
		t.Fatal("adb unsupported")
	}
	r = req(1024, 10, 10)
	r.Family = "macos"
	if _, err := Pick([]Node{n}, r, s); err == nil {
		t.Fatal("macos unsupported")
	}
	r = req(1024, 10, 10)
	r.LicensePool = "win"
	if _, err := Pick([]Node{n}, r, s); err != nil {
		t.Fatal(err)
	}
	n.Devices = []DeviceLoad{{Driver: "libvirt", LicensePool: "win", Res: model.Resources{VCPUs: 1, RAMMB: 1}}}
	if _, err := Pick([]Node{n}, r, s); err == nil {
		t.Fatal("pool exhausted")
	}

	mac := Node{ID: "m", Name: "mac", Online: true, Arch: "arm64", HostCores: 8, HostRAMMB: 16384,
		Drivers: map[string]DriverCaps{"orchard": {Families: []string{"macos"}, Services: []string{"ssh", "vnc"}, FixedSlots: 2, Healthy: true}}}
	mr := Request{Family: "macos", Drivers: []string{"orchard"}, Res: model.Resources{VCPUs: 4, RAMMB: 999999}, Services: []string{"ssh"}}
	for i := 0; i < 2; i++ {
		if _, err := Pick([]Node{mac}, mr, s); err != nil {
			t.Fatalf("slot %d: %v", i, err)
		}
		mac.Devices = append(mac.Devices, DeviceLoad{Driver: "orchard"})
	}
	if _, err := Pick([]Node{mac}, mr, s); err == nil {
		t.Fatal("only 2 macOS VMs per Mac")
	}
}

func TestLeastLoaded(t *testing.T) {
	s := model.DefaultSettings()
	a, b := homelab(), homelab()
	b.ID, b.Name = "n2", "pc"
	a.Devices = []DeviceLoad{{Driver: "libvirt", Res: model.Resources{VCPUs: 1, RAMMB: 8000}}}
	p, err := Pick([]Node{a, b}, req(1024, 10, 10), s)
	if err != nil || p.NodeID != "n2" {
		t.Fatalf("want n2, got %v %v", p, err)
	}
	a.Online = false
	if p, _ := Pick([]Node{a}, req(1024, 10, 10), s); p.NodeID != "" {
		t.Fatal("offline node picked")
	}
}

func TestQuota(t *testing.T) {
	q := model.Quota{MaxMachines: 2, MaxRAMMB: 8192, MaxPhones: 1, MaxTTLHours: 48}
	u := model.Usage{Machines: 1, RAMMB: 4096}
	if err := CheckQuota(q, u, QuotaRequest{Res: model.Resources{RAMMB: 4096}, TTLHours: 24}); err != nil {
		t.Fatal(err)
	}
	if err := CheckQuota(q, u, QuotaRequest{Res: model.Resources{RAMMB: 4097}, TTLHours: 24}); err == nil {
		t.Fatal("ram quota")
	}
	if err := CheckQuota(q, model.Usage{Machines: 2}, QuotaRequest{TTLHours: 1}); err == nil {
		t.Fatal("machine quota")
	}
	if err := CheckQuota(q, u, QuotaRequest{TTLHours: 0}); err == nil {
		t.Fatal("ttl required")
	}
	if err := CheckQuota(q, model.Usage{Phones: 1}, QuotaRequest{Phone: true, TTLHours: 1}); err == nil {
		t.Fatal("phone quota")
	}
	if err := CheckQuota(model.Quota{}, model.Usage{Machines: 1000}, QuotaRequest{}); err != nil {
		t.Fatal("zero = unlimited")
	}
	if e := model.AsError(CheckQuota(q, model.Usage{Machines: 2}, QuotaRequest{TTLHours: 1})); e.Status() != 422 {
		t.Fatal("status")
	}
}

// The homelab situation: libvirt has no Windows golden image, docker-qemu
// hands out SR-IOV VFs to Linux and Windows guests from the same pool.
func TestGoldenImageGPUFamiliesSharedVFs(t *testing.T) {
	n := homelab()
	n.Drivers = map[string]DriverCaps{
		"libvirt":     {Families: []string{"linux", "windows"}, Services: []string{"ssh", "rdp"}, Healthy: true, GPUMode: "sriov", GPUSlots: 2, GPUFamilies: []string{"linux", "windows"}},
		"docker-qemu": {Families: []string{"linux", "windows"}, Services: []string{"ssh", "rdp"}, Healthy: true, GPUMode: "sriov", GPUSlots: 2, GPUFamilies: []string{"linux", "windows"}},
	}
	s := model.DefaultSettings()
	r := req(4096, 0, 50)
	r.Drivers = []string{"libvirt", "docker-qemu"}
	r.GPU = true
	r.Images = map[string]string{"libvirt": "local:windows-11-pro.qcow2", "docker-qemu": "docker://dockurr/windows"}
	p, err := Pick([]Node{n}, r, s)
	if err != nil || p.Driver != "docker-qemu" {
		t.Fatalf("want docker-qemu (no golden image for libvirt): %+v %v", p, err)
	}
	r.Drivers = []string{"libvirt"}
	if _, err := Pick([]Node{n}, r, s); err == nil || !strings.Contains(err.Error(), "windows-11-pro.qcow2 is not on this node") {
		t.Fatalf("missing golden image not reported: %v", err)
	}
	n.LocalImages = []string{"windows-11-pro.qcow2"}
	if p, err := Pick([]Node{n}, r, s); err != nil || p.Driver != "libvirt" {
		t.Fatalf("golden image present: %+v %v", p, err)
	}
	// One VF used by docker-qemu and one by libvirt: the shared pool of 2 is full.
	n.Devices = []DeviceLoad{{Driver: "docker-qemu", GPU: true, Res: model.Resources{RAMMB: 1024}}, {Driver: "libvirt", GPU: true, Res: model.Resources{RAMMB: 1024}}}
	if _, err := Pick([]Node{n}, r, s); err == nil || !strings.Contains(err.Error(), "all 2 sriov slots in use") {
		t.Fatalf("shared VF pool not counted: %v", err)
	}
	// VirGL can't serve Windows guests.
	n.Devices = nil
	n.Drivers["libvirt"] = DriverCaps{Families: []string{"linux", "windows"}, Services: []string{"ssh", "rdp"}, Healthy: true, GPUMode: "virgl", GPUSlots: -1, GPUFamilies: []string{"linux"}}
	if _, err := Pick([]Node{n}, r, s); err == nil || !strings.Contains(err.Error(), "can't be used by windows") {
		t.Fatalf("virgl for windows: %v", err)
	}
}

func TestHelpfulMessages(t *testing.T) {
	n := homelab() // 16384 MB RAM limit
	s := model.DefaultSettings()
	_, err := Pick([]Node{n}, req(20000, 0, 10), s)
	if err == nil || !strings.Contains(err.Error(), "not enough RAM: 20000 MB requested, 16384 MB free of 16384 MB") {
		t.Errorf("RAM: %v", err)
	}
	r := req(1024, 0, 10)
	r.Services = []string{"adb"}
	if _, err := Pick([]Node{n}, r, s); err == nil || !strings.Contains(err.Error(), "service adb not supported (supported: ssh, rdp, vnc, http, https)") {
		t.Errorf("service: %v", err)
	}
	r = req(1024, 0, 10)
	r.Family = "macos"
	if _, err := Pick([]Node{n}, r, s); err == nil || !strings.Contains(err.Error(), "family macos not supported (supported: linux, windows)") {
		t.Errorf("family: %v", err)
	}
	q := model.Quota{MaxRAMMB: 8192}
	err = CheckQuota(q, model.Usage{RAMMB: 6144}, QuotaRequest{Res: model.Resources{RAMMB: 4096}})
	if err == nil || err.Error() != "quota exceeded for RAM: 4096 MB requested, 6144 MB of your 8192 MB already used (2048 MB left)" {
		t.Errorf("quota: %v", err)
	}
}

func TestDrainingAndFeatures(t *testing.T) {
	st := model.DefaultSettings()
	mk := func(id string, draining, artifacts bool) Node {
		return Node{ID: id, Name: id, Online: true, Arch: "x86_64", HostCores: 8, HostRAMMB: 16384, HostStorageGB: 500, Draining: draining,
			Drivers: map[string]DriverCaps{"libvirt": {Healthy: true, Services: []string{"ssh"}, BackupArtifacts: artifacts, Backends: []string{"a"}}}}
	}
	req := Request{Drivers: []string{"libvirt"}, Res: model.Resources{VCPUs: 1, RAMMB: 512, StorageGB: 10}}
	if _, err := Pick([]Node{mk("n1", true, true)}, req, st); err == nil || !strings.Contains(err.Error(), "draining") {
		t.Fatalf("draining node picked: %v", err)
	}
	req.NeedBackupArtifacts = true
	p, err := Pick([]Node{mk("n1", false, false), mk("n2", false, true)}, req, st)
	if err != nil || p.NodeID != "n2" {
		t.Fatalf("backup artifacts: %v %v", p, err)
	}
	req.ExcludeNodes = []string{"n2"}
	if _, err := Pick([]Node{mk("n2", false, true)}, req, st); err == nil {
		t.Fatal("excluded node picked")
	}
	req.ExcludeNodes, req.Backend = nil, "b"
	if why := Fit(mk("n2", false, true), "libvirt", req, st); !strings.Contains(why, "backend b") {
		t.Fatalf("backend: %q", why)
	}
	req.Backend = ""
	if why := Fit(mk("n2", true, true), "libvirt", req, st); why != "" {
		t.Fatalf("fit ignores draining: %q", why)
	}
}

func TestArchImages(t *testing.T) {
	s := model.DefaultSettings()
	x86 := homelab()
	arm := homelab()
	arm.ID, arm.Name, arm.Arch = "n2", "pi", "arm64"
	arm.HostRAMMB, arm.Limits.RAMMB = 65536, 65536 // more free RAM: preferred when eligible
	arm.Drivers = map[string]DriverCaps{
		"libvirt":     {Families: []string{"linux"}, Services: []string{"ssh"}, Healthy: true},
		"docker-qemu": {Families: []string{"linux"}, Services: []string{"ssh"}, Healthy: true},
	}
	x86.Drivers["docker-qemu"] = DriverCaps{Families: []string{"linux"}, Services: []string{"ssh"}, Healthy: true}
	r := Request{
		Family: "linux", Arch: []string{"x86_64"}, Drivers: []string{"docker-qemu", "libvirt"},
		Res: model.Resources{VCPUs: 1, RAMMB: 1024, StorageGB: 10}, Services: []string{"ssh"},
		Images: map[string]string{"libvirt": "https://x/amd64.qcow2", "docker-qemu": "docker://qemux/qemu"},
	}

	// Without an arm64 variant the arm64 node is not eligible.
	p, err := Pick([]Node{x86, arm}, r, s)
	if err != nil || p.NodeID != "n1" {
		t.Fatalf("want x86 node: %+v %v", p, err)
	}
	r.NodeID = "n2"
	if _, err := Pick([]Node{x86, arm}, r, s); err == nil || !strings.Contains(err.Error(), "architecture arm64 not supported by template (supported: x86_64)") {
		t.Fatalf("arch not reported: %v", err)
	}

	// The arm64 variant only has libvirt.
	r.ArchImages = map[string]map[string]string{"arm64": {"libvirt": "https://x/arm64.qcow2"}}
	p, err = Pick([]Node{x86, arm}, r, s)
	if err != nil || p.NodeID != "n2" || p.Driver != "libvirt" {
		t.Fatalf("want arm64 libvirt: %+v %v", p, err)
	}
	r.Drivers = []string{"docker-qemu"}
	if _, err := Pick([]Node{x86, arm}, r, s); err == nil || !strings.Contains(err.Error(), "pi/docker-qemu: template has no arm64 image") {
		t.Fatalf("missing variant driver not reported: %v", err)
	}

	// local: images of the variant are checked on the node.
	r.Drivers = []string{"libvirt"}
	r.ArchImages["arm64"]["libvirt"] = "local:nixos-arm64.qcow2"
	if _, err := Pick([]Node{x86, arm}, r, s); err == nil || !strings.Contains(err.Error(), "nixos-arm64.qcow2 is not on this node") {
		t.Fatalf("variant local image: %v", err)
	}

	// Nodes that don't report an arch (old agents) get the default images.
	r.NodeID = ""
	arm.Arch = ""
	if p, err := Pick([]Node{arm}, r, s); err != nil || p.NodeID != "n2" {
		t.Fatalf("unknown arch: %+v %v", p, err)
	}
}

func TestFitArchImages(t *testing.T) {
	s := model.DefaultSettings()
	arm := homelab()
	arm.Arch = "arm64"
	arm.Drivers["docker-qemu"] = DriverCaps{Families: []string{"linux"}, Services: []string{"ssh"}, Healthy: true}
	r := Request{Family: "linux", Arch: []string{"x86_64"}, Res: model.Resources{VCPUs: 1, RAMMB: 1024, StorageGB: 10},
		Images:     map[string]string{"libvirt": "https://x/amd64.qcow2", "docker-qemu": "docker://q"},
		ArchImages: map[string]map[string]string{"arm64": {"libvirt": "https://x/arm64.qcow2"}}}
	if why := Fit(arm, "libvirt", r, s); why != "" {
		t.Fatalf("arm64 variant: %q", why)
	}
	if why := Fit(arm, "docker-qemu", r, s); !strings.Contains(why, "no arm64 image") {
		t.Fatalf("driver without variant image: %q", why)
	}
	r.ArchImages = nil
	if why := Fit(arm, "libvirt", r, s); !strings.Contains(why, "architecture arm64") {
		t.Fatalf("arch: %q", why)
	}
}
