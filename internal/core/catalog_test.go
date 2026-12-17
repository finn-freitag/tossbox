package core

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/finn-freitag/tossbox/internal/catalog"
	"github.com/finn-freitag/tossbox/internal/config"
	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/scheduler"
	"github.com/finn-freitag/tossbox/internal/store"
)

func multiArchTemplate() *catalog.Template {
	return &catalog.Template{
		ID: "nixos", Family: "linux", Arch: []string{"x86_64"},
		Images: map[string]catalog.Image{
			"libvirt":     {URL: "https://example.com/amd64.qcow2"},
			"docker-qemu": {URL: "docker://qemux/qemu"},
		},
		Params: map[string]string{"docker_qemu.boot_image": "https://example.com/amd64.qcow2"},
		ArchVariants: map[string]catalog.ArchVariant{"arm64": {
			Images: map[string]catalog.Image{
				"libvirt":     {URL: "local:nixos-arm64.qcow2"},
				"docker-qemu": {URL: "docker://qemux/qemu-arm"},
			},
			Params: map[string]string{"docker_qemu.boot_image": "local:nixos-arm64.qcow2"},
		}},
	}
}

func TestAvailableDriversByArch(t *testing.T) {
	tpl := multiArchTemplate()
	healthy := map[string]scheduler.DriverCaps{"libvirt": {Healthy: true}, "docker-qemu": {Healthy: true}}
	arm := scheduler.Node{Online: true, Arch: "arm64", Drivers: healthy}
	x86 := scheduler.Node{Online: true, Arch: "x86_64", Drivers: healthy}
	riscv := scheduler.Node{Online: true, Arch: "riscv64", Drivers: healthy}

	if got := availableDrivers(tpl, []scheduler.Node{arm, riscv}); len(got) != 0 {
		t.Fatalf("arm64 without the local image / riscv64 must offer nothing: %v", got)
	}
	arm.LocalImages = []string{"nixos-arm64.qcow2"}
	if got := availableDrivers(tpl, []scheduler.Node{arm}); !got["libvirt"] || !got["docker-qemu"] {
		t.Fatalf("arm64 with local image: %v", got)
	}
	if got := availableDrivers(tpl, []scheduler.Node{x86}); !got["libvirt"] || !got["docker-qemu"] {
		t.Fatalf("x86_64: %v", got)
	}

	want := map[string][]string{"arm64": {"docker-qemu", "libvirt"}, "x86_64": {"docker-qemu", "libvirt"}}
	if got := archDrivers(tpl); !reflect.DeepEqual(got, want) {
		t.Fatalf("archDrivers %v", got)
	}
	if archDrivers(&catalog.Template{Images: tpl.Images}) != nil {
		t.Fatal("template without arch runs anywhere")
	}
}

func TestSchedImages(t *testing.T) {
	tpl := multiArchTemplate()
	imgs, params, _ := tpl.ForArch("arm64")
	got := schedImages(imgs, params)
	want := map[string]string{"libvirt": "local:nixos-arm64.qcow2", "docker-qemu": "local:nixos-arm64.qcow2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("arm64 %v", got)
	}
	got = schedImages(tpl.Images, tpl.Params)
	if got["docker-qemu"] != "docker://qemux/qemu" || got["libvirt"] != "https://example.com/amd64.qcow2" {
		t.Fatalf("x86_64 %v", got)
	}
}

// A personal template captured from a multi-arch catalog template is one
// image of one driver and arch: the base's arch variants must not let it
// schedule on other architectures or drivers.
func TestUserTemplateIsSingleArch(t *testing.T) {
	base := multiArchTemplate()
	raw, _ := json.Marshal(base)
	ut := &store.UserTemplate{ID: "t1", Name: "mine", Family: "linux", Driver: "libvirt", Arch: "arm64",
		ArtifactID: "a1", Template: raw}
	tpl := userCatalogTemplate(ut)
	if len(tpl.ArchVariants) != 0 {
		t.Fatalf("arch variants kept: %v", tpl.ArchVariants)
	}
	if !reflect.DeepEqual(tpl.Archs(), []string{"arm64"}) || !reflect.DeepEqual(tpl.Drivers(), []string{"libvirt"}) {
		t.Fatalf("archs %v drivers %v", tpl.Archs(), tpl.Drivers())
	}
	if got := archDrivers(tpl); !reflect.DeepEqual(got, map[string][]string{"arm64": {"libvirt"}}) {
		t.Fatalf("arch drivers: %v", got)
	}
	caps := map[string]scheduler.DriverCaps{
		"libvirt":     {Healthy: true, ImageCapture: true},
		"docker-qemu": {Healthy: true, ImageCapture: true},
	}
	x86 := scheduler.Node{ID: "x", Name: "x", Online: true, Arch: "x86_64", HostCores: 8, HostRAMMB: 65536, HostStorageGB: 500, Drivers: caps}
	arm := scheduler.Node{ID: "a", Name: "a", Online: true, Arch: "arm64", HostCores: 8, HostRAMMB: 8192, HostStorageGB: 500, Drivers: caps}
	req := scheduler.Request{Family: "linux", Arch: tpl.Arch, Drivers: tpl.Drivers(), NeedImageCapture: true,
		Res: model.Resources{VCPUs: 1, RAMMB: 512, StorageGB: 10}, Images: schedImages(tpl.Images, tpl.Params)}
	p, err := scheduler.Pick([]scheduler.Node{x86, arm}, req, model.DefaultSettings())
	if err != nil || p.NodeID != "a" || p.Driver != "libvirt" {
		t.Fatalf("placement %+v %v", p, err)
	}
	req.NodeID = "x"
	if _, err := scheduler.Pick([]scheduler.Node{x86, arm}, req, model.DefaultSettings()); err == nil {
		t.Fatal("user template scheduled on another arch")
	}
}

// ssh-config and the device view's connect strings use the same host.
func TestConnectHost(t *testing.T) {
	s := &Service{cfg: &config.Config{GatewayTailscaleAddress: "100.64.0.1"}}
	for _, c := range []struct{ exposure, want string }{
		{model.ExposurePublic, "box.tb.example"},
		{model.ExposureTailscale, "100.64.0.1"},
		{model.ExposureNone, "10.0.0.5"},
	} {
		if got := s.connectHost(&store.Device{Exposure: c.exposure}, "box.tb.example", "10.0.0.5"); got != c.want {
			t.Errorf("%s: %s, want %s", c.exposure, got, c.want)
		}
	}
	if got := s.connectHost(&store.Device{Exposure: model.ExposureNone}, "box.tb.example", ""); got != "box.tb.example" {
		t.Errorf("none without node: %s", got)
	}
}

// Android template with an emulator arm64 variant: the backend of the node's
// architecture decides which nodes offer the driver.
func TestAvailableDriversBackendByArch(t *testing.T) {
	tpl := &catalog.Template{
		ID: "android-emulator", Family: "android", Arch: []string{"x86_64"},
		Images: map[string]catalog.Image{"android": {URL: "sdk:system-images;android-35;google_apis_playstore;x86_64", Format: "dir"}},
		Params: map[string]string{"android.backend": "emulator"},
		ArchVariants: map[string]catalog.ArchVariant{"arm64": {
			Images: map[string]catalog.Image{"android": {URL: "sdk:system-images;android-35;google_apis_playstore;arm64-v8a", Format: "dir"}},
		}},
	}
	drv := func(backends ...string) map[string]scheduler.DriverCaps {
		return map[string]scheduler.DriverCaps{"android": {Healthy: true, Backends: backends}}
	}
	linuxArm := scheduler.Node{Online: true, Arch: "arm64", OS: "linux", Drivers: drv("redroid")}
	if got := availableDrivers(tpl, []scheduler.Node{linuxArm}); len(got) != 0 {
		t.Fatalf("redroid-only arm64 node: %v", got)
	}
	mac := scheduler.Node{Online: true, Arch: "arm64", OS: "darwin", Drivers: drv("emulator")}
	if got := availableDrivers(tpl, []scheduler.Node{mac}); !got["android"] {
		t.Fatalf("mac: %v", got)
	}
	if TemplateBackend(tpl.Params) != "emulator" {
		t.Fatal("template backend")
	}
}

func TestDeviceBackend(t *testing.T) {
	spec := json.RawMessage(`{"params":{"android.backend":"redroid"}}`)
	if got := deviceBackend(nil, spec); got != "redroid" {
		t.Fatalf("template backend: %q", got)
	}
	if got := deviceBackend(map[string]string{"backend": "emulator"}, spec); got != "emulator" {
		t.Fatalf("device param wins: %q", got)
	}
	if got := deviceBackend(nil, nil); got != "" {
		t.Fatalf("none: %q", got)
	}
}
