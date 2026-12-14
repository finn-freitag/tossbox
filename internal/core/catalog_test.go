package core

import (
	"reflect"
	"testing"

	"github.com/finn-freitag/tossbox/internal/catalog"
	"github.com/finn-freitag/tossbox/internal/scheduler"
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
