package catalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

const yamlTpl = `
id: debian-13
name: Debian 13
family: linux
guest_profile: cloud-init
readiness: ssh
supported_services: [ssh, vnc]
min_resources: { vcpus: 1, ram_mb: 512, storage_gb: 8 }
images:
  libvirt:
    url: https://example.com/debian.qcow2
    format: qcow2
`

func TestLoadDirAndURL(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "debian-13.yaml"), []byte(yamlTpl), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"schema":1,"templates":[{"id":"win11","family":"windows","license":true,"images":{"libvirt":{"url":"local:win11.qcow2","format":"qcow2"}}}]}`))
	}))
	defer srv.Close()

	c := New([]string{dir, srv.URL, "http://127.0.0.1:1/unreachable.json"})
	n, errs := c.Reload(context.Background())
	if n != 2 || len(errs) != 1 {
		t.Fatalf("n=%d errs=%v", n, errs)
	}
	d, ok := c.Get("debian-13")
	if !ok || d.DefaultUser != "tossbox" || d.ServicePort("ssh") != 22 || d.DefaultResources.RAMMB != 512 {
		t.Fatalf("bad template %+v", d)
	}
	w, _ := c.Get("win11")
	if !w.License || w.Drivers()[0] != "libvirt" {
		t.Fatalf("bad win template %+v", w)
	}
}

const multiArchJSON = `{"schema":1,"templates":[{"id":"debian-13","family":"linux","arch":["x86_64"],
"images":{"libvirt":{"url":"https://example.com/amd64.qcow2","format":"qcow2"},"docker-qemu":{"url":"docker://qemux/qemu","format":"container"}},
"params":{"os_variant":"debian13","docker_qemu.boot_image":"https://example.com/amd64.qcow2"},
"arch_variants":{"aarch64":{"images":{"libvirt":{"url":"https://example.com/arm64.qcow2","format":"qcow2"}},"params":{"firmware":"efi"}}}}]}`

func TestArchVariants(t *testing.T) {
	tpls, err := parseCatalog([]byte(multiArchJSON))
	if err != nil {
		t.Fatal(err)
	}
	c := New(nil)
	c.Set(tpls...)
	tpl, _ := c.Get("debian-13")

	if got := tpl.Archs(); len(got) != 2 || got[0] != "arm64" || got[1] != "x86_64" {
		t.Fatalf("archs %v (aarch64 must be normalized)", got)
	}
	if got := tpl.Drivers(); len(got) != 2 {
		t.Fatalf("drivers %v", got)
	}
	imgs, params, ok := tpl.ForArch("arm64")
	if !ok || imgs["libvirt"].URL != "https://example.com/arm64.qcow2" || len(imgs) != 1 {
		t.Fatalf("arm64 images %v ok=%v", imgs, ok)
	}
	if params["firmware"] != "efi" || params["os_variant"] != "debian13" {
		t.Fatalf("arm64 params not merged: %v", params)
	}
	if tpl.Params["firmware"] != "" {
		t.Fatal("merging modified the default params")
	}
	for _, arch := range []string{"x86_64", "amd64", ""} {
		imgs, params, ok := tpl.ForArch(arch)
		if !ok || imgs["libvirt"].URL != "https://example.com/amd64.qcow2" || params["firmware"] != "" {
			t.Fatalf("%q: images %v params %v ok=%v", arch, imgs, params, ok)
		}
	}
	if _, _, ok := tpl.ForArch("riscv64"); ok {
		t.Fatal("riscv64 must not have images")
	}
	if got := tpl.DriversFor("arm64"); len(got) != 1 || got[0] != "libvirt" {
		t.Fatalf("arm64 drivers %v", got)
	}
	if tpl.DriversFor("riscv64") != nil {
		t.Fatal("riscv64 drivers")
	}

	// No arch at all: any architecture gets the default images.
	any := Template{ID: "x", Images: map[string]Image{"lxc": {URL: "incus:images:debian/13"}}}
	if _, _, ok := any.ForArch("arm64"); !ok || any.Archs() != nil {
		t.Fatal("template without arch must run anywhere")
	}
}

func TestLocalImage(t *testing.T) {
	if got := LocalImage("libvirt", Image{URL: "local:win.qcow2"}, nil); got != "win.qcow2" {
		t.Fatal(got)
	}
	boot := map[string]string{"docker_qemu.boot_image": "local:nixos.qcow2"}
	if got := LocalImage("docker-qemu", Image{URL: "docker://qemux/qemu"}, boot); got != "nixos.qcow2" {
		t.Fatal(got)
	}
	if got := LocalImage("libvirt", Image{URL: "https://x/y.qcow2"}, boot); got != "" {
		t.Fatal(got)
	}
}

// New image schemes and formats (sdk:, incus:<remote>:<alias>, vhdx, dir) are
// opaque to the dashboard: the loader keeps them, and only local: images
// need a file on the node (per driver, e.g. qcow2 for proxmox, vhdx for hyperv).
func TestNewImageSchemesAndFormats(t *testing.T) {
	tpls, err := parseCatalog([]byte(`{"schema":1,"templates":[{"id":"x","family":"bsd","images":{
"incus-vm":{"url":"incus:images:freebsd/14.2","format":"squashfs"},
"hyperv":{"url":"local:windows-11-pro.vhdx","format":"vhdx"},
"proxmox":{"url":"local:windows-11-pro.qcow2","format":"qcow2"},
"android":{"url":"sdk:system-images;android-35;google_apis_playstore;x86_64","format":"dir"}},
"params":{"hyperv.secure_boot":"off","cpu_mode":"host","android.backend":"emulator"}}]}`))
	if err != nil || len(tpls) != 1 {
		t.Fatal(err)
	}
	tp := tpls[0]
	if err := tp.normalize(); err != nil {
		t.Fatal(err)
	}
	if got := tp.Drivers(); len(got) != 4 {
		t.Fatalf("drivers %v", got)
	}
	for drv, want := range map[string]string{"hyperv": "windows-11-pro.vhdx", "proxmox": "windows-11-pro.qcow2", "incus-vm": "", "android": ""} {
		if got := LocalImage(drv, tp.Images[drv], tp.Params); got != want {
			t.Errorf("%s: local image %q, want %q", drv, got, want)
		}
	}
}
