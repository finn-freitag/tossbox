package core

import (
	"testing"
	"time"

	"github.com/finn-freitag/tossbox/internal/store"
)

func fullView() *DeviceView {
	return &DeviceView{
		ID: "d", InternalIP: "10.0.0.5", Allowlist: []string{"1.2.3.4/32"}, Params: map[string]string{"k": "v"},
		Services:      []ServiceView{{Name: "ssh", Port: 40000, Username: "tossbox", Password: "secret", Connect: "ssh -p 40000 tossbox@x"}},
		PasswordReset: PasswordResetView{Supported: true},
		Backups:       BackupsView{Supported: true, Items: []store.Backup{{ID: "b"}}},
		Shares:        []store.DeviceShare{{Username: "bob"}},
		Access:        "owner",
	}
}

func TestForRole(t *testing.T) {
	v := fullView()
	o := forRole(v, RoleOwner, "admin")
	if o.Access != "admin" || o.Shared || o.Shares != nil || o.Services[0].Password != "secret" {
		t.Fatalf("owner view: %+v", o)
	}
	m := forRole(v, RoleManager, "manager")
	if !m.Shared || m.Services[0].Password != "secret" || !m.PasswordReset.Supported || !m.Backups.Supported || m.Shares != nil {
		t.Fatalf("manager view: %+v", m)
	}
	u := forRole(v, RoleUser, "user")
	if u.Services[0].Password != "secret" || u.Services[0].Connect == "" || u.PasswordReset.Supported || u.Backups.Supported {
		t.Fatalf("user view: %+v", u)
	}
	vw := forRole(v, RoleViewer, "viewer")
	s := vw.Services[0]
	if s.Password != "" || s.Username != "" || s.Connect != "" || s.Name != "ssh" || vw.InternalIP != "" || len(vw.Allowlist) != 0 ||
		len(vw.Params) != 0 || len(vw.Backups.Items) != 0 || vw.Backups.Items == nil {
		t.Fatalf("viewer view leaks: %+v", vw)
	}
	// The original is untouched.
	if v.Services[0].Password != "secret" || v.Access != "owner" || len(v.Shares) != 1 {
		t.Fatal("forRole modified its input")
	}
}

func TestRoleOrder(t *testing.T) {
	if !(RoleNone < RoleViewer && RoleViewer < RoleUser && RoleUser < RoleManager && RoleManager < RoleOwner) {
		t.Fatal("role order")
	}
	for _, n := range []string{"viewer", "user", "manager"} {
		r, ok := ParseShareRole(n)
		if !ok || r.String() != n {
			t.Fatalf("ParseShareRole(%q)", n)
		}
	}
	if _, ok := ParseShareRole("owner"); ok {
		t.Fatal("owner is not a share role")
	}
}

func TestSanitizeUsername(t *testing.T) {
	for in, want := range map[string]string{
		"alice":            "alice",
		"Bob Smith":        "Bob-Smith",
		"../../etc":        "etc",
		"jörg@example.com": "j-rg@example.com",
		"":                 "",
	} {
		if got := sanitizeUsername(in); got != want {
			t.Errorf("sanitizeUsername(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFmtLeft(t *testing.T) {
	for d, want := range map[time.Duration]string{59 * time.Minute: "59 min", time.Hour: "1 h", 90 * time.Minute: "1 h 30 min"} {
		if got := fmtLeft(d); got != want {
			t.Errorf("fmtLeft(%v) = %q, want %q", d, got, want)
		}
	}
}
