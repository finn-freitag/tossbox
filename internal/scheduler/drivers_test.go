package scheduler

import (
	"reflect"
	"strings"
	"testing"

	"github.com/finn-freitag/tossbox/internal/model"
)

func driverNode(id, arch, os string, drivers map[string]DriverCaps) Node {
	return Node{ID: id, Name: id, Online: true, Arch: arch, OS: os, HostCores: 16, HostRAMMB: 65536, HostStorageGB: 1000, Drivers: drivers}
}

var smallRes = model.Resources{VCPUs: 2, RAMMB: 2048, StorageGB: 20}

// Default services must not require what the driver doesn't offer (vnc on
// incus-vm, proxmox, hyperv), but a service the user asked for does.
func TestWantServicesNarrowedByDriver(t *testing.T) {
	s := model.DefaultSettings()
	n := driverNode("n", "x86_64", "linux", map[string]DriverCaps{
		"incus-vm": {Families: []string{"linux", "bsd"}, Services: []string{"ssh", "rdp", "http", "https"}, Healthy: true},
	})
	supported := []string{"ssh", "rdp", "vnc"}
	r := Request{Family: "linux", Drivers: []string{"incus-vm"}, Res: smallRes, WantServices: []string{"ssh", "vnc"}, Supported: supported}
	if _, err := Pick([]Node{n}, r, s); err != nil {
		t.Fatalf("default services with vnc: %v", err)
	}
	if got := EffectiveServices(n.Drivers["incus-vm"], r.WantServices, supported); !reflect.DeepEqual(got, []string{"ssh"}) {
		t.Fatalf("effective %v", got)
	}
	// Explicit vnc is refused.
	r = Request{Family: "linux", Drivers: []string{"incus-vm"}, Res: smallRes, Services: []string{"vnc"}}
	if _, err := Pick([]Node{n}, r, s); err == nil || !strings.Contains(err.Error(), "service vnc not supported") {
		t.Fatalf("explicit vnc: %v", err)
	}
	// Only vnc wanted: falls back to the template's other remote access.
	if got := EffectiveServices(n.Drivers["incus-vm"], []string{"vnc"}, supported); !reflect.DeepEqual(got, []string{"ssh", "rdp"}) {
		t.Fatalf("fallback %v", got)
	}
	// Nothing in common: no placement.
	r = Request{Family: "linux", Drivers: []string{"incus-vm"}, Res: smallRes, WantServices: []string{"vnc"}, Supported: []string{"vnc"}}
	if _, err := Pick([]Node{n}, r, s); err == nil || !strings.Contains(err.Error(), "none of the services") {
		t.Fatalf("no common service: %v", err)
	}
	// Drivers that report no services keep the wanted list.
	if got := EffectiveServices(DriverCaps{}, []string{"ssh", "vnc"}, supported); len(got) != 2 {
		t.Fatalf("old agent %v", got)
	}
}

func TestUnhealthyDriverSkipped(t *testing.T) {
	s := model.DefaultSettings()
	bad := driverNode("bad", "x86_64", "linux", map[string]DriverCaps{
		"proxmox": {Families: []string{"linux"}, Services: []string{"ssh"}, Healthy: false, Message: "API token rejected"},
	})
	good := driverNode("good", "x86_64", "linux", map[string]DriverCaps{
		"proxmox": {Families: []string{"linux"}, Services: []string{"ssh"}, Healthy: true},
	})
	r := Request{Family: "linux", Drivers: []string{"proxmox"}, Res: smallRes, WantServices: []string{"ssh"}, Supported: []string{"ssh"}}
	p, err := Pick([]Node{bad, good}, r, s)
	if err != nil || p.NodeID != "good" {
		t.Fatalf("got %v %v", p, err)
	}
	_, err = Pick([]Node{bad}, r, s)
	if err == nil || !strings.Contains(err.Error(), "driver unhealthy: API token rejected") {
		t.Fatalf("message lost: %v", err)
	}
}

func TestOfflinePolicyPerDriver(t *testing.T) {
	s := model.DefaultSettings()
	n := driverNode("n", "x86_64", "linux", map[string]DriverCaps{
		"hyperv":  {Families: []string{"windows"}, Services: []string{"ssh", "rdp"}, Healthy: true},
		"android": {Families: []string{"android"}, Services: []string{"adb"}, Healthy: true, NetworkPolicies: []string{"offline"}},
	})
	r := Request{Family: "windows", Drivers: []string{"hyperv"}, Res: smallRes, NetworkPolicy: model.NetworkOffline}
	if _, err := Pick([]Node{n}, r, s); err == nil || !strings.Contains(err.Error(), "network policy offline not supported") {
		t.Fatalf("hyperv offline: %v", err)
	}
	r = Request{Family: "android", Drivers: []string{"android"}, Res: smallRes, NetworkPolicy: model.NetworkOffline}
	if _, err := Pick([]Node{n}, r, s); err != nil {
		t.Fatalf("android offline: %v", err)
	}
}

// The android emulator's arm64 variant runs on macOS nodes only; Linux arm64
// nodes (redroid) must not get it.
func TestEmulatorArm64OnlyOnDarwin(t *testing.T) {
	s := model.DefaultSettings()
	caps := func(backends ...string) map[string]DriverCaps {
		return map[string]DriverCaps{"android": {Families: []string{"android"}, Services: []string{"adb"}, Healthy: true, Backends: backends}}
	}
	linuxArm := driverNode("linux-arm", "arm64", "linux", caps("redroid"))
	linuxArmLying := driverNode("linux-arm2", "arm64", "linux", caps("redroid", "emulator"))
	mac := driverNode("mac", "arm64", "darwin", caps("emulator"))
	x86 := driverNode("x86", "x86_64", "linux", caps("redroid", "emulator"))
	r := Request{
		Family: "android", Arch: []string{"x86_64"}, Drivers: []string{"android"}, Res: smallRes,
		Services: []string{"adb"}, Backend: "emulator",
		Images:       map[string]string{"android": "sdk:system-images;android-35;google_apis_playstore;x86_64"},
		ArchImages:   map[string]map[string]string{"arm64": {"android": "sdk:system-images;android-35;google_apis_playstore;arm64-v8a"}},
		ArchBackends: map[string]string{"arm64": "emulator"},
	}
	p, err := Pick([]Node{linuxArm, linuxArmLying, mac}, r, s)
	if err != nil || p.NodeID != "mac" {
		t.Fatalf("got %v %v", p, err)
	}
	if _, err := Pick([]Node{linuxArm, linuxArmLying}, r, s); err == nil {
		t.Fatal("emulator on Linux arm64 must not be picked")
	}
	if p, err := Pick([]Node{linuxArm, x86}, r, s); err != nil || p.NodeID != "x86" {
		t.Fatalf("x86_64 emulator: %v %v", p, err)
	}
	// Unknown OS (older agents) isn't blocked by the OS rule, only by the backend list.
	old := driverNode("old", "arm64", "", caps("emulator"))
	if _, err := Pick([]Node{old}, r, s); err != nil {
		t.Fatalf("unknown OS: %v", err)
	}
	// The arch variant's backend wins over the template-wide one.
	r.Backend, r.ArchBackends = "redroid", map[string]string{"arm64": "emulator"}
	if _, err := Pick([]Node{linuxArm}, r, s); err == nil || !strings.Contains(err.Error(), "backend emulator not available") {
		t.Fatalf("variant backend: %v", err)
	}
	if p, err := Pick([]Node{x86}, r, s); err != nil || p.NodeID != "x86" {
		t.Fatalf("x86 keeps redroid: %v %v", p, err)
	}
}

func TestLocalVHDXAndQcow2PerDriver(t *testing.T) {
	s := model.DefaultSettings()
	n := driverNode("n", "x86_64", "windows", map[string]DriverCaps{
		"hyperv":  {Families: []string{"windows"}, Services: []string{"ssh", "rdp"}, Healthy: true},
		"proxmox": {Families: []string{"windows"}, Services: []string{"ssh", "rdp"}, Healthy: true},
	})
	n.LocalImages = []string{"windows-11-pro.vhdx"}
	img := map[string]string{"hyperv": "local:windows-11-pro.vhdx", "proxmox": "local:windows-11-pro.qcow2"}
	r := Request{Family: "windows", Drivers: []string{"hyperv", "proxmox"}, Res: smallRes, Images: img}
	p, err := Pick([]Node{n}, r, s)
	if err != nil || p.Driver != "hyperv" {
		t.Fatalf("got %v %v", p, err)
	}
	r.Drivers = []string{"proxmox"}
	if _, err := Pick([]Node{n}, r, s); err == nil || !strings.Contains(err.Error(), "windows-11-pro.qcow2 is not on this node") {
		t.Fatalf("proxmox needs the qcow2: %v", err)
	}
}

func TestOffersBackend(t *testing.T) {
	c := DriverCaps{Backends: []string{"firecracker"}}
	if !c.OffersBackend("") || !c.OffersBackend("firecracker") || c.OffersBackend("cloud-hypervisor") {
		t.Fatal("backend check")
	}
	if !(DriverCaps{}).OffersBackend("virtual-machine") {
		t.Fatal("drivers without backends have no choice")
	}
}
