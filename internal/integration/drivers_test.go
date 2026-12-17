package integration

import (
	"strings"
	"testing"

	"github.com/finn-freitag/tossbox/internal/catalog"
	"github.com/finn-freitag/tossbox/internal/config"
	"github.com/finn-freitag/tossbox/internal/core"
	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
)

// Drivers without vnc (incus-vm, proxmox, hyperv) host templates that support
// vnc: default services are narrowed to the driver's, explicit ones refused;
// unhealthy drivers are skipped and their message is reported.
func TestDriverServicesAndHealth(t *testing.T) {
	e := setup(t, func(_ *config.Config, d *core.Deps) {
		d.Catalog.Set(catalog.Template{
			ID: "bsd-vm", Name: "FreeBSD", Family: "bsd", GuestProfile: "cloud-init", Readiness: "ssh",
			SupportedServices: []string{"ssh", "rdp", "vnc"},
			MinResources:      catalog.Resources{VCPUs: 1, RAMMB: 512, StorageGB: 8},
			DefaultResources:  catalog.Resources{VCPUs: 1, RAMMB: 1024, StorageGB: 10},
			Images: map[string]catalog.Image{
				"incus-vm": {URL: "incus:images:freebsd/14", Format: "qcow2"},
				"proxmox":  {URL: "https://example.com/f.qcow2", Format: "qcow2"},
			},
		})
	})
	if code := e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil); code != 200 {
		t.Fatalf("login: %d", code)
	}
	var res struct {
		Node            struct{ ID string } `json:"node"`
		EnrollmentToken string              `json:"enrollment_token"`
	}
	if code := e.do("POST", "/api/nodes", map[string]string{"name": "n1", "address": "127.0.0.1"}, &res); code != 201 {
		t.Fatalf("node: %d", code)
	}
	a, err := enrollAgent(t, e.grpcAddr, res.EnrollmentToken)
	if err != nil {
		t.Fatal(err)
	}
	a.caps = &agentv1.Capabilities{
		Arch: "x86_64", Os: "linux", HostCores: 8, HostRamMb: 32768, HostStorageGb: 1000,
		Drivers: []*agentv1.DriverCapabilities{
			{Name: "incus-vm", Families: []string{"linux", "bsd"}, Services: []string{"ssh", "rdp", "http", "https"}, Healthy: true},
			{Name: "proxmox", Families: []string{"linux", "bsd"}, Services: []string{"ssh", "rdp"}, Healthy: false, Message: "API token rejected"},
		},
	}
	if _, err := a.connect(e.grpcAddr, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "node online", func() bool {
		var n map[string]any
		e.do("GET", "/api/nodes/"+res.Node.ID, nil, &n)
		return n["status"] == "online"
	})

	// Template availability only counts the healthy driver.
	var opts struct {
		Templates []struct {
			ID               string   `json:"id"`
			AvailableDrivers []string `json:"available_drivers"`
		} `json:"templates"`
	}
	if code := e.do("GET", "/api/create-options", nil, &opts); code != 200 || len(opts.Templates) != 1 ||
		len(opts.Templates[0].AvailableDrivers) != 1 || opts.Templates[0].AvailableDrivers[0] != "incus-vm" {
		t.Fatalf("create options: %d %+v", code, opts)
	}

	// Default services the driver offers (the scheduler unit tests cover
	// narrowing of defaults the driver lacks).
	var dev struct {
		Driver   string
		Services []struct{ Name string }
	}
	if code := e.do("POST", "/api/devices", map[string]any{"name": "bsd one", "template_id": "bsd-vm"}, &dev); code != 201 || dev.Driver != "incus-vm" {
		t.Fatalf("create: %d %+v", code, dev)
	}
	for _, s := range dev.Services {
		if s.Name == "vnc" {
			t.Fatalf("vnc must not be exposed on incus-vm: %+v", dev.Services)
		}
	}
	// Asking for vnc explicitly is a validation error naming the driver.
	if code := e.do("POST", "/api/devices", map[string]any{"name": "bsd two", "template_id": "bsd-vm", "services": []string{"vnc"}}, nil); code != 400 {
		t.Fatalf("explicit vnc: %d", code)
	}
	// The unhealthy driver can't be requested; the error carries its message.
	var apiErr struct {
		Error string `json:"error"`
	}
	if code := e.do("POST", "/api/devices", map[string]any{"name": "bsd three", "template_id": "bsd-vm", "driver": "proxmox"}, &apiErr); code != 503 || !strings.Contains(apiErr.Error, "driver unhealthy: API token rejected") {
		t.Fatalf("unhealthy driver: %d %+v", code, apiErr)
	}
}
