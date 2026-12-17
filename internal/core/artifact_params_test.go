package core

import (
	"encoding/json"
	"reflect"
	"testing"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/finn-freitag/tossbox/internal/catalog"
	"github.com/finn-freitag/tossbox/internal/store"
)

func TestArtifactTemplateParams(t *testing.T) {
	for _, c := range []struct {
		name   string
		params map[string]string
		info   map[string]string
		want   map[string]string
	}{
		{"no metadata keeps params", map[string]string{"firmware": "efi", "tpm": "true"}, nil,
			map[string]string{"firmware": "efi", "tpm": "true"}},
		{"windows secure boot + tpm", map[string]string{"docker_qemu.version": "11"},
			map[string]string{"firmware": "uefi-secureboot", "tpm": "2.0", "machine": "q35", "disk_bus": "sata", "net_model": "e1000e", "video": "vga"},
			map[string]string{"docker_qemu.version": "11", "firmware": "efi", "secure_boot": "true", "tpm": "true",
				"machine": "q35", "disk_bus": "sata", "net_model": "e1000e", "video": "vga"}},
		{"uefi without tpm overrides the template", map[string]string{"firmware": "efi", "secure_boot": "true", "tpm": "true"},
			map[string]string{"firmware": "uefi", "machine": "q35"},
			map[string]string{"firmware": "efi", "secure_boot": "false", "tpm": "false", "machine": "q35"}},
		{"bios", map[string]string{"firmware": "efi"}, map[string]string{"firmware": "bios", "machine": "pc"},
			map[string]string{"secure_boot": "false", "tpm": "false", "machine": "pc"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			orig := map[string]string{}
			for k, v := range c.params {
				orig[k] = v
			}
			got := artifactTemplateParams(c.params, &agentv1.ArtifactInfo{Params: c.info})
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			if !reflect.DeepEqual(c.params, orig) {
				t.Fatalf("input modified: %v", c.params)
			}
		})
	}
}

// A Windows image captured with Secure Boot and TPM must come back with
// UEFI + Secure Boot + TPM, not BIOS.
func TestUserTemplateBootParams(t *testing.T) {
	base, _ := json.Marshal(&catalog.Template{ID: "windows-11-pro", Family: "windows", Params: map[string]string{"docker_qemu.version": "11"}})
	info, _ := protojson.Marshal(&agentv1.ArtifactInfo{Driver: "libvirt", Arch: "x86_64",
		Params: map[string]string{"firmware": "uefi-secureboot", "tpm": "2.0", "machine": "q35", "disk_bus": "sata"}})
	tpl := userCatalogTemplate(&store.UserTemplate{ID: "t1", Name: "win", Family: "windows", Driver: "libvirt", Arch: "x86_64",
		ArtifactID: "a1", Template: base, Info: info})
	p := tpl.Params
	if p["firmware"] != "efi" || p["secure_boot"] != "true" || p["tpm"] != "true" || p["disk_bus"] != "sata" || p["docker_qemu.version"] != "11" {
		t.Fatalf("params: %v", p)
	}
}

func TestArtifactTemplateParamsHyperV(t *testing.T) {
	got := artifactTemplateParams(map[string]string{"x": "y"}, &agentv1.ArtifactInfo{Params: map[string]string{
		"generation": "2", "secure_boot": "MicrosoftWindows", "tpm": "2.0", "family": "windows"}})
	want := map[string]string{"x": "y", "hyperv.secure_boot": "on", "tpm": "true"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	got = artifactTemplateParams(nil, &agentv1.ArtifactInfo{Params: map[string]string{"generation": "2", "secure_boot": "off"}})
	want = map[string]string{"hyperv.secure_boot": "off", "tpm": "false"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestValidateArtifactInfo(t *testing.T) {
	ok := &agentv1.ArtifactInfo{Format: "qcow2", Arch: "x86_64", Backend: "qemu", Compression: "zstd", MinStorageGb: 20,
		Params: map[string]string{"machine": "q35", "disk_bus": "virtio", "net_model": "e1000e", "video": "qxl", "firmware": "uefi"}}
	if err := validateArtifactInfo(ok); err != nil {
		t.Fatalf("valid info: %v", err)
	}
	for name, mod := range map[string]func(*agentv1.ArtifactInfo){
		"format":   func(i *agentv1.ArtifactInfo) { i.Format = "qcow2\" evil=\"1" },
		"arch":     func(i *agentv1.ArtifactInfo) { i.Arch = "x86 64" },
		"backend":  func(i *agentv1.ArtifactInfo) { i.Backend = "../x" },
		"storage":  func(i *agentv1.ArtifactInfo) { i.MinStorageGb = 1 << 40 },
		"negative": func(i *agentv1.ArtifactInfo) { i.MinStorageGb = -1 },
		"machine":  func(i *agentv1.ArtifactInfo) { i.Params["machine"] = "q35<x>" },
		"ctrl":     func(i *agentv1.ArtifactInfo) { i.Params["firmware"] = "a\nb" },
	} {
		i := proto.Clone(ok).(*agentv1.ArtifactInfo)
		mod(i)
		if validateArtifactInfo(i) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Even if one slips through, bad values never reach the template params.
	out := artifactTemplateParams(nil, &agentv1.ArtifactInfo{Params: map[string]string{"machine": "q35\"><x", "video": "qxl"}})
	if _, bad := out["machine"]; bad || out["video"] != "qxl" {
		t.Errorf("params: %v", out)
	}
}
