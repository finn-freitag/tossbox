package core

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/finn-freitag/tossbox/internal/catalog"
	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/scheduler"
	"github.com/finn-freitag/tossbox/internal/store"
)

// A personal template is of one driver and one architecture, even if the
// template it was saved from has arch variants: only matching nodes are
// candidates.
func TestUserTemplateSchedulesOnMatchingDriverAndArch(t *testing.T) {
	base, _ := json.Marshal(&catalog.Template{
		ID: "debian-12", Family: "linux",
		ArchVariants: map[string]catalog.ArchVariant{"arm64": {Images: map[string]catalog.Image{"libvirt": {URL: "https://x/arm64.qcow2"}}}},
	})
	tpl := userCatalogTemplate(&store.UserTemplate{ID: "t1", Name: "mine", Family: "linux", Driver: "libvirt", Arch: "x86_64", ArtifactID: "a1", Template: base})
	if len(tpl.ArchVariants) != 0 || len(tpl.Arch) != 1 || tpl.Arch[0] != "x86_64" {
		t.Fatalf("arch handling: variants=%v arch=%v", tpl.ArchVariants, tpl.Arch)
	}
	caps := func(drv string) map[string]scheduler.DriverCaps {
		return map[string]scheduler.DriverCaps{drv: {Families: []string{"linux"}, Services: []string{"ssh"}, Healthy: true, ImageCapture: true}}
	}
	node := func(id, arch, drv string) scheduler.Node {
		return scheduler.Node{ID: id, Name: id, Online: true, Arch: arch, HostCores: 8, HostRAMMB: 32768, HostStorageGB: 500, Drivers: caps(drv)}
	}
	nodes := []scheduler.Node{node("arm", "arm64", "libvirt"), node("dockerx86", "x86_64", "docker-qemu"), node("x86", "x86_64", "libvirt")}
	req := scheduler.Request{
		Family: tpl.Family, Arch: tpl.Arch, Drivers: []string{"libvirt"}, // the template's driver only
		Res: model.Resources{VCPUs: 1, RAMMB: 1024, StorageGB: 10}, Services: []string{"ssh"},
		Images: schedImages(tpl.Images, tpl.Params), NeedImageCapture: true,
	}
	p, err := scheduler.Pick(nodes, req, model.DefaultSettings())
	if err != nil || p.NodeID != "x86" || p.Driver != "libvirt" {
		t.Fatalf("pick: %+v %v", p, err)
	}
	req.NodeID = "arm"
	if _, err := scheduler.Pick(nodes, req, model.DefaultSettings()); err == nil || !strings.Contains(err.Error(), "architecture arm64 not supported") {
		t.Fatalf("arm64 node: %v", err)
	}
}
