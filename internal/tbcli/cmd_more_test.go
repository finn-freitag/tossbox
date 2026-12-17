package tbcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResizeAndExtend(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	f.addDevice("box", nil)
	out := ta.mustRun(t, "resize", "box", "--vcpus", "4", "--ram", "8G", "--disk", "100G")
	r := f.last("POST", "/api/devices/")
	if !strings.HasSuffix(r.Path, "/resize") || r.Body["vcpus"] != 4.0 || r.Body["ram_mb"] != 8192.0 || r.Body["storage_gb"] != 100.0 || r.Body["apply"] != "auto" {
		t.Fatalf("resize request: %s %v", r.Path, r.Body)
	}
	if !strings.Contains(out, "box now has") {
		t.Errorf("output: %s", out)
	}
	ta.mustRun(t, "resize", "box", "--cpu-cap", "50", "--apply", "restart")
	if r := f.last("POST", "/api/devices/"); r.Body["cpu_cap_percent"] != 50.0 || r.Body["apply"] != "restart" {
		t.Errorf("cap request: %v", r.Body)
	}
	if code := ta.run("resize", "box"); code != ExitUsage {
		t.Errorf("no change: exit %d", code)
	}
	if code := ta.run("resize", "box", "--vcpus", "2", "--apply", "later"); code != ExitUsage {
		t.Errorf("bad apply: exit %d", code)
	}

	// Recipients (managers) extend through the extend endpoint, not PATCH.
	f.setRole("manager")
	ta.mustRun(t, "extend", "box", "2h")
	if r := f.last("POST", "/api/devices/"); !strings.HasSuffix(r.Path, "/extend") || r.Body["hours"] != 2.0 {
		t.Errorf("extend request: %s %v", r.Path, r.Body)
	}
	if code := ta.run("extend", "box", "2h", "--from-now"); code != ExitUsage {
		t.Errorf("--from-now as recipient: exit %d", code)
	}
}

func TestShare(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	f.addDevice("box", nil)
	if out := ta.mustRun(t, "share", "add", "box", "bob", "--role", "manager"); !strings.Contains(out, "shared with bob as manager") {
		t.Errorf("share add: %s", out)
	}
	if r := f.last("POST", "/api/devices/"); r.Body["username"] != "bob" || r.Body["role"] != "manager" {
		t.Errorf("share body: %v", r.Body)
	}
	if out := ta.mustRun(t, "share", "ls", "box"); !strings.Contains(out, "bob") || !strings.Contains(out, "manager") {
		t.Errorf("share ls: %s", out)
	}
	if code := ta.run("share", "add", "box", "bob", "--role", "root"); code != ExitUsage {
		t.Errorf("bad role: exit %d", code)
	}
	ta.mustRun(t, "share", "rm", "box", "bob")
	if r := f.last("DELETE", "/api/devices/"); !strings.HasSuffix(r.Path, "/shares/u-bob") {
		t.Errorf("unshare request: %s", r.Path)
	}
	if code := ta.run("share", "rm", "box", "nobody"); code != ExitNotFound {
		t.Errorf("unknown share: exit %d", code)
	}

	// A recipient can only leave: the user is resolved via /api/auth/me.
	f.setRole("user")
	if code := ta.run("share", "rm", "box", "bob"); code != ExitUsage {
		t.Errorf("recipient removing others: exit %d", code)
	}
	ta.mustRun(t, "share", "rm", "box", "finn")
	if r := f.last("DELETE", "/api/devices/"); !strings.HasSuffix(r.Path, "/shares/u1") {
		t.Errorf("leave request: %s", r.Path)
	}
}

func TestBackupExportAndOffNode(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	f.addDevice("box", nil)
	ta.mustRun(t, "backup", "create", "box", "--name", "before", "--export", "--wait")
	if r := f.last("POST", "/api/devices/"); r.Body["export"] != true || r.Body["name"] != "before" {
		t.Errorf("create body: %v", r.Body)
	}
	ta.mustRun(t, "backup", "create", "box", "--name", "plain", "--export=false", "--wait")
	if r := f.last("POST", "/api/devices/"); r.Body["export"] != false {
		t.Errorf("create --export=false body: %v", r.Body)
	}
	ta.mustRun(t, "backup", "create", "box", "--name", "default", "--wait")
	if r := f.last("POST", "/api/devices/"); r.Body["export"] != nil {
		t.Errorf("create without flag sent export: %v", r.Body)
	}
	out := ta.mustRun(t, "backup", "export", "box", "before", "--wait")
	if r := f.last("POST", "/api/devices/"); !strings.HasSuffix(r.Path, "/export") {
		t.Errorf("export request: %s", r.Path)
	}
	if !strings.Contains(out, "stored off the node") {
		t.Errorf("export output: %s", out)
	}
	if out := ta.mustRun(t, "backup", "list", "box"); !strings.Contains(out, "off-node ready") {
		t.Errorf("list: %s", out)
	}
	ta.mustRun(t, "backup", "schedule", "box", "--every", "1d", "--export")
	if r := f.last("PUT", "/api/devices/"); r.Body["export"] != true {
		t.Errorf("schedule body: %v", r.Body)
	}
	ta.mustRun(t, "backup", "rm", "box", "before", "--keep-export")
	if r := f.last("DELETE", "/api/devices/"); !strings.HasSuffix(r.Path, "?keep_export=true") {
		t.Errorf("rm request: %s", r.Path)
	}

	// tb backups lists the off-node backups, also those of deleted devices.
	if out := ta.run("backups"); out != 0 || !strings.Contains(ta.errb.String(), "No off-node backups") {
		t.Errorf("empty list: %d %s", out, ta.errb)
	}
	now := time.Now()
	f.addOffNode("aaaa1111-0000-4000-8000-000000000000", "before", "box", true, now.Add(-2*time.Hour))
	f.addOffNode("bbbb2222-0000-4000-8000-000000000000", "old", "gone", false, now.Add(-time.Hour))
	out = ta.mustRun(t, "backups")
	if !strings.Contains(out, "before") || !strings.Contains(out, "gone (deleted)") || !strings.Contains(out, "5.0 MiB") {
		t.Errorf("backups: %s", out)
	}
	ta.mustRun(t, "backups", "--all")
	if r := f.last("GET", "/api/backups"); r.Path != "/api/backups?all=true" {
		t.Errorf("--all request: %s", r.Path)
	}
}

func TestBackupDownload(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	f.more.payload = []byte(strings.Repeat("0123456789", 100))
	id := "aaaa1111-0000-4000-8000-000000000000"
	f.addOffNode(id, "before", "box", true, time.Now())
	dir := t.TempDir()

	// Without -o the server's file name is used, reduced to its base name.
	t.Chdir(dir)
	out := ta.mustRun(t, "backup", "download", "before")
	got, err := os.ReadFile(filepath.Join(dir, "web-1-20260101-1200.tar.zst"))
	if err != nil || string(got) != string(f.more.payload) || !strings.Contains(out, "web-1-20260101-1200.tar.zst") {
		t.Fatalf("download: %v %q", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, id+".tar.zst.part")); err == nil {
		t.Error("partial file left")
	}

	// An existing output file is never overwritten; --continue resumes.
	dst := filepath.Join(dir, "b.tar")
	os.WriteFile(dst, f.more.payload[:300], 0o600)
	if code := ta.run("backup", "download", id, "-o", dst); code != ExitConflict {
		t.Errorf("existing file: exit %d", code)
	}
	ta.mustRun(t, "backup", "download", id, "-o", dst, "--continue")
	if got, _ := os.ReadFile(dst); string(got) != string(f.more.payload) {
		t.Errorf("resumed file: %d bytes", len(got))
	}
	if r := f.last("GET", "/api/backups/"+id+"/download"); r.Header.Get("Range") != "bytes=300-" {
		t.Errorf("range header: %q", r.Header.Get("Range"))
	}

	// Resuming an already complete file (HTTP 416) succeeds after the
	// checksum check; a longer file is an error.
	ta.mustRun(t, "backup", "download", id, "-o", dst, "--continue")
	if got, _ := os.ReadFile(dst); string(got) != string(f.more.payload) {
		t.Errorf("complete file changed: %d bytes", len(got))
	}
	long := filepath.Join(dir, "long.tar")
	os.WriteFile(long, append(append([]byte{}, f.more.payload...), 'x'), 0o600)
	if code := ta.run("backup", "download", id, "-o", long, "--continue"); code == 0 {
		t.Error("file longer than the backup accepted")
	}
	full := filepath.Join(dir, "fullbad.tar")
	os.WriteFile(full, []byte(strings.Repeat("X", len(f.more.payload))), 0o600)
	if code := ta.run("backup", "download", id, "-o", full, "--continue"); code == 0 || !strings.Contains(ta.errb.String(), "checksum mismatch") {
		t.Errorf("corrupt complete file: exit %d %s", code, ta.errb)
	}

	// A resume with a corrupt head is detected by the checksum.
	bad := filepath.Join(dir, "bad.tar")
	os.WriteFile(bad, []byte(strings.Repeat("X", 300)), 0o600)
	if code := ta.run("backup", "download", id, "-o", bad, "--continue"); code == 0 || !strings.Contains(ta.errb.String(), "checksum mismatch") {
		t.Errorf("corrupt resume: exit %d %s", code, ta.errb)
	}

	// stdout.
	if out := ta.mustRun(t, "backup", "download", id, "-o", "-"); out != string(f.more.payload) {
		t.Errorf("stdout download: %d bytes", len(out))
	}
	if code := ta.run("backup", "download", "nope"); code != ExitNotFound {
		t.Errorf("unknown backup: exit %d", code)
	}
}

func TestBackupRestoreNew(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	id := "aaaa1111-0000-4000-8000-000000000000"
	f.addOffNode(id, "before", "box", false, time.Now())
	out := ta.mustRun(t, "backup", "restore-new", "before", "--name", "copy", "--node", "pi", "--ttl", "6h", "--wait")
	r := f.last("POST", "/api/backups/"+id+"/restore")
	if r == nil || r.Body["name"] != "copy" || r.Body["node_id"] != "n2" || r.Body["ttl_hours"] != 6.0 {
		t.Fatalf("restore request: %+v", r)
	}
	if len(strings.Fields(out)) != 1 {
		t.Errorf("stdout should be the device id only: %q", out)
	}
	if code := ta.run("backup", "restore-new", id, "--stopped", "--wait"); code != ExitUsage {
		t.Errorf("--stopped --wait: exit %d", code)
	}
	if code := ta.run("backup", "restore-new", id, "--node", "mars"); code != ExitNotFound {
		t.Errorf("unknown node: exit %d", code)
	}
}

func TestPersonalTemplates(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	f.addDevice("box", nil)
	if out := ta.mustRun(t, "template", "ls"); out != "" || !strings.Contains(ta.errb.String(), "No personal templates") {
		t.Errorf("empty ls: %q %s", out, ta.errb)
	}
	out := ta.mustRun(t, "template", "save", "box", "--name", "Golden", "--generalize", "--wait")
	r := f.last("POST", "/api/devices/")
	if !strings.HasSuffix(r.Path, "/save-as-template") || r.Body["name"] != "Golden" || r.Body["generalize"] != true {
		t.Errorf("save request: %s %v", r.Path, r.Body)
	}
	if !strings.Contains(out, "is ready: tb create user:") {
		t.Errorf("save output: %s", out)
	}
	if code := ta.run("template", "save", "box"); code != ExitUsage {
		t.Errorf("save without name: exit %d", code)
	}
	if out := ta.mustRun(t, "template", "ls"); !strings.Contains(out, "Golden") || !strings.Contains(out, "libvirt/x86_64") || !strings.Contains(out, "ready") {
		t.Errorf("ls: %s", out)
	}
	// 'tb templates' still lists the catalog.
	if out := ta.mustRun(t, "templates"); !strings.Contains(out, "debian-13") {
		t.Errorf("templates: %s", out)
	}
	if code := ta.run("template", "rm", "Golden"); code == 0 {
		t.Error("rm without confirmation succeeded")
	}
	ta.mustRun(t, "template", "rm", "Golden", "--yes")
	if len(f.more.userTpls) != 0 {
		t.Errorf("template not deleted: %v", f.more.userTpls)
	}
	if code := ta.run("template", "rm", "Golden", "--yes"); code != ExitNotFound {
		t.Errorf("rm unknown: exit %d", code)
	}
}

func TestMoveAndDrain(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	f.addDevice("box", nil)
	out := ta.mustRun(t, "move", "box", "--node", "pi", "--wait")
	r := f.last("POST", "/api/devices/")
	if !strings.HasSuffix(r.Path, "/move") || r.Body["node_id"] != "n2" {
		t.Errorf("move request: %s %v", r.Path, r.Body)
	}
	if !strings.Contains(out, "box now runs on pi") {
		t.Errorf("move output: %s", out)
	}
	if code := ta.run("move", "box", "--node", "mars"); code != ExitNotFound {
		t.Errorf("unknown node: exit %d", code)
	}
	// No --node: the scheduler chooses, the body stays empty.
	f.more.moves = nil
	ta.mustRun(t, "move", "box")
	if r := f.last("POST", "/api/devices/"); r.Body != nil {
		t.Errorf("move without node sent %v", r.Body)
	}

	out = ta.mustRun(t, "node", "drain", "homelab")
	if r := f.last("POST", "/api/nodes/"); r.Path != "/api/nodes/n1/drain" {
		t.Errorf("drain request: %s", r.Path)
	}
	if !strings.Contains(out, "1 move(s) queued") || !strings.Contains(out, "gpu-box") || !strings.Contains(out, "has a GPU") {
		t.Errorf("drain output: %s", out)
	}
	if out := ta.mustRun(t, "node", "undrain", "homelab"); !strings.Contains(out, "takes new devices again") {
		t.Errorf("undrain output: %s", out)
	}
	if r := f.last("POST", "/api/nodes/"); r.Path != "/api/nodes/n1/undrain" {
		t.Errorf("undrain request: %s", r.Path)
	}
	// Non-admins get the server's refusal as exit code.
	f.failOn["POST /api/nodes/n1/drain"] = &apiErr{403, "forbidden", "admin only"}
	if code := ta.run("node", "drain", "homelab"); code != ExitAuth {
		t.Errorf("drain as user: exit %d", code)
	}
}
