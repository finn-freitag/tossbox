package tbcli

import (
	"encoding/json"
	"flag"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoginWithToken(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, nil)
	ta.Stdin = strings.NewReader(testToken + "\n")
	ta.mustRun(t, "login", f.srv.URL+"/api/", "--token-stdin", "--profile", "work")

	st, err := os.Stat(ta.env["TOSSBOX_CONFIG"])
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("config mode %v, want 0600", st.Mode().Perm())
	}
	cfg, _ := ta.loadConfig()
	if cfg.Current != "work" || cfg.Profiles["work"].URL != f.srv.URL || cfg.Profiles["work"].Token != testToken {
		t.Fatalf("config = %+v %+v", cfg, cfg.Profiles["work"])
	}
	if out := ta.mustRun(t, "whoami"); !strings.Contains(out, "finn") {
		t.Errorf("whoami: %q", out)
	}
	if out := ta.mustRun(t, "profiles"); !strings.Contains(out, "* ") || !strings.Contains(out, "work") {
		t.Errorf("profiles: %q", out)
	}

	// A wrong token is rejected and not saved.
	ta.Stdin = strings.NewReader("tbt_wrong\n")
	if code := ta.run("login", f.srv.URL, "--token-stdin", "--profile", "bad"); code != ExitAuth {
		t.Errorf("bad token: exit %d (%s)", code, ta.errb)
	}
	cfg, _ = ta.loadConfig()
	if _, ok := cfg.Profiles["bad"]; ok {
		t.Error("bad profile saved")
	}
}

func TestLoginWithPasswordCreatesAndLogoutRevokesToken(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, nil)
	ta.Stdin = strings.NewReader("hunter2\n")
	ta.mustRun(t, "login", f.srv.URL, "--username", "finn", "--password-stdin")

	tokReq := f.last("POST", "/api/me/tokens")
	if tokReq == nil || tokReq.Header.Get("X-Tossbox-CSRF") != "1" || tokReq.Header.Get("Authorization") != "" {
		t.Fatalf("token request = %+v", tokReq)
	}
	cfg, _ := ta.loadConfig()
	p := cfg.Profiles[defaultProfile]
	if p == nil || p.TokenID == "" || !strings.HasPrefix(p.Token, "tbt_new") {
		t.Fatalf("profile = %+v", p)
	}
	if len(f.tokens) != 2 {
		t.Fatalf("tokens = %v", f.tokens)
	}
	ta.mustRun(t, "logout")
	if len(f.tokens) != 1 {
		t.Errorf("token not revoked: %v", f.tokens)
	}
	cfg, _ = ta.loadConfig()
	if len(cfg.Profiles) != 0 {
		t.Errorf("profiles left: %v", cfg.Profiles)
	}

	ta.Stdin = strings.NewReader("wrong\n")
	if code := ta.run("login", f.srv.URL, "--username", "finn", "--password-stdin"); code != ExitAuth {
		t.Errorf("wrong password: exit %d", code)
	}
}

func TestLoginNeedsTerminalOrFlags(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, nil)
	if code := ta.run("login", f.srv.URL); code != ExitUsage {
		t.Errorf("exit %d", code)
	}
	// Interactive: empty token -> username/password.
	ta.terminal = true
	ta.Stdin = strings.NewReader("\nfinn\nhunter2\n")
	ta.mustRun(t, "login", f.srv.URL)
}

func TestNotLoggedIn(t *testing.T) {
	ta := newTestApp(t, nil)
	if code := ta.run("list"); code != ExitAuth {
		t.Errorf("exit %d", code)
	}
	if !strings.Contains(ta.errb.String(), "tb login") {
		t.Errorf("stderr %q", ta.errb)
	}
}

func TestEnvOverridesProfile(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, nil)
	ta.Stdin = strings.NewReader(testToken + "\n")
	ta.mustRun(t, "login", f.srv.URL, "--token-stdin")

	// Another dashboard via TOSSBOX_URL without a token: the profile's token
	// must not be sent there.
	other := newFakeAPI(t)
	ta.env["TOSSBOX_URL"] = other.srv.URL
	if code := ta.run("list"); code != ExitAuth {
		t.Errorf("exit %d", code)
	}
	ta.env["TOSSBOX_TOKEN"] = testToken
	ta.mustRun(t, "list")
	if r := other.last("GET", "/api/devices"); r == nil {
		t.Error("request did not go to TOSSBOX_URL")
	}
	// Unknown explicit profile.
	if code := ta.run("--profile", "nope", "list"); code != ExitUsage {
		t.Errorf("unknown profile: exit %d", code)
	}
}

func TestCreateWaitSSH(t *testing.T) {
	f := newFakeAPI(t)
	f.readyAfter = 3
	ta := newTestApp(t, f)
	id := strings.TrimSpace(ta.mustRun(t, "create", "debian-13", "--ttl", "90m", "--ram", "4G", "--disk", "30G",
		"--vcpus", "4", "--node", "homelab", "--network", "offline", "--service", "ssh,http", "--param", "k=v", "--gpu=false"))
	req := f.last("POST", "/api/devices")
	b := req.Body
	if b["template_id"] != "debian-13" || b["ttl_hours"] != 2.0 || b["node_id"] != "n1" || b["network_policy"] != "offline" || b["gpu"] != false {
		t.Fatalf("create body = %v", b)
	}
	if res := b["resources"].(map[string]any); res["ram_mb"] != 4096.0 || res["storage_gb"] != 30.0 || res["vcpus"] != 4.0 {
		t.Errorf("resources = %v", res)
	}
	if name, _ := b["name"].(string); !strings.HasPrefix(name, "debian-13-") || len(name) != len("debian-13-")+6 {
		t.Errorf("generated name %q", name)
	}
	if !looksLikeUUID(id) {
		t.Fatalf("create printed %q", id)
	}

	// tb ssh without a device uses the created one and waits for it.
	ta.mustRun(t, "ssh", "--", "uname", "-a")
	if len(ta.execs) != 1 {
		t.Fatalf("execs = %v", ta.execs)
	}
	e := ta.execs[0]
	if e.name != "/usr/bin/ssh" {
		t.Errorf("exec %s", e.name)
	}
	args := strings.Join(e.args, " ")
	if !strings.Contains(args, "-p 40000") || !strings.Contains(args, "StrictHostKeyChecking=accept-new") ||
		!strings.HasSuffix(args, "tossbox@"+b["name"].(string)+".tb.example uname -a") {
		t.Errorf("ssh args: %s", args)
	}
	if !strings.Contains(ta.errb.String(), "Waiting for") {
		t.Errorf("no wait message: %s", ta.errb)
	}

	// With sshpass and no SSH keys on the account, the password is passed
	// through the environment, never on the command line.
	ta.have["sshpass"] = true
	ta.execs = nil
	ta.mustRun(t, "ssh")
	e = ta.execs[0]
	if e.name != "/usr/bin/sshpass" || e.args[0] != "-e" || !slices.Contains(e.env, "SSHPASS=pw-"+b["name"].(string)) {
		t.Errorf("sshpass exec = %+v", e.name)
	}
	if strings.Contains(strings.Join(e.args, " "), "pw-") {
		t.Error("password on the command line")
	}
	// Without sshpass on a terminal, the password is shown unless the
	// account has SSH keys.
	ta.have["sshpass"] = false
	ta.terminal = true
	ta.mustRun(t, "ssh")
	if !strings.Contains(ta.errb.String(), "Password for tossbox: pw-") {
		t.Errorf("no password hint: %s", ta.errb)
	}
	f.sshKeys = []string{"ssh-ed25519 AAAA"}
	ta.mustRun(t, "ssh")
	if strings.Contains(ta.errb.String(), "pw-") {
		t.Errorf("password shown although the account has keys: %s", ta.errb)
	}
	if code := ta.run("ssh", "--password"); code != ExitUsage {
		t.Errorf("--password without sshpass: exit %d", code)
	}
	ta.terminal = false
	// The exit code of ssh is passed through.
	ta.execCode = 42
	if code := ta.run("ssh", "--", "false"); code != 42 {
		t.Errorf("exit %d", code)
	}
	ta.execCode = 0
	// --print shows the command.
	if out := ta.mustRun(t, "ssh", "--print", "-i", "/k/id", "-o", "ServerAliveInterval=30"); !strings.HasPrefix(out, "ssh -p 40000 ") ||
		!strings.Contains(out, "-i /k/id -o ServerAliveInterval=30 tossbox@") {
		t.Errorf("print: %q", out)
	}
}

func TestCreateWaitJSONAndFormat(t *testing.T) {
	f := newFakeAPI(t)
	f.readyAfter = 2
	ta := newTestApp(t, f)
	out := ta.mustRun(t, "create", "Debian 13 (Trixie)", "--name", "ci-box", "--ttl", "4h", "--wait", "--json")
	var d map[string]any
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if d["ready"] != true || d["future_field"] != "kept" || d["name"] != "ci-box" {
		t.Errorf("device = %v", d)
	}
	out = ta.mustRun(t, "show", "ci-box", "--format", `{{.ID}} {{.Host}} {{(.Service "ssh").Port}} {{.User}} {{.Password}}`)
	if want := d["id"].(string) + " ci-box.tb.example 40000 tossbox pw-ci-box\n"; out != want {
		t.Errorf("format = %q, want %q", out, want)
	}
}

func TestCreateErrors(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	if code := ta.run("create", "debian-13"); code != ExitUsage || !strings.Contains(ta.errb.String(), "--ttl") {
		t.Errorf("no ttl: exit %d %s", code, ta.errb)
	}
	if code := ta.run("create", "debian"); code != ExitNotFound || !strings.Contains(ta.errb.String(), "debian-13") {
		t.Errorf("unknown template: exit %d %s", code, ta.errb)
	}
	if code := ta.run("create", "debian-13", "--ttl", "4h", "--node", "nope"); code != ExitNotFound {
		t.Errorf("unknown node: exit %d", code)
	}
	if code := ta.run("create", "debian-13", "--ttl", "4x"); code != ExitUsage {
		t.Errorf("bad ttl: exit %d", code)
	}
	f.failOn["POST /api/devices"] = &apiErr{422, "quota_exceeded", "quota exceeded for RAM"}
	if code := ta.run("create", "debian-13", "--ttl", "4h"); code != ExitQuota {
		t.Errorf("quota: exit %d", code)
	}
	f.failOn["POST /api/devices"] = &apiErr{503, "no_capacity", "no node has capacity"}
	if code := ta.run("create", "debian-13", "--ttl", "4h"); code != ExitQuota {
		t.Errorf("capacity: exit %d", code)
	}
	ta.env["TOSSBOX_TOKEN"] = "wrong"
	if code := ta.run("templates"); code != ExitAuth {
		t.Errorf("bad token: exit %d", code)
	}
}

func TestWaitFailureAndTimeout(t *testing.T) {
	f := newFakeAPI(t)
	f.readyAfter = 1 << 30
	ta := newTestApp(t, f)
	f.addDevice("slow", func(d map[string]any) { d["state"], d["ready"] = "provisioning", false })
	f.addDevice("broken", func(d map[string]any) {
		d["state"], d["ready"], d["status_message"] = "failed", false, "image download failed"
	})
	if code := ta.run("wait", "slow", "--timeout", "30ms"); code != ExitTimeout {
		t.Errorf("timeout: exit %d %s", code, ta.errb)
	}
	if code := ta.run("wait", "broken"); code != ExitDeviceFailed || !strings.Contains(ta.errb.String(), "image download failed") {
		t.Errorf("failed: exit %d %s", code, ta.errb)
	}
	f.addDevice("off", func(d map[string]any) { d["power"], d["state"] = "stopped", "stopped" })
	if code := ta.run("wait", "off"); code != ExitConflict {
		t.Errorf("stopped: exit %d", code)
	}
}

func TestDeviceResolution(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	a := f.addDevice("Alpha", nil)
	f.addDevice("beta", nil)
	for _, arg := range []string{"Alpha", "alpha", "alpha.tb.example", a["id"].(string), a["id"].(string)[:8]} {
		if out := ta.mustRun(t, "show", arg, "--format", "{{.Name}}"); out != "Alpha\n" {
			t.Errorf("%s -> %q", arg, out)
		}
	}
	if code := ta.run("show", "gamma"); code != ExitNotFound {
		t.Errorf("missing: exit %d", code)
	}
	if code := ta.run("show", "abc0"); code != ExitUsage || !strings.Contains(ta.errb.String(), "several") {
		t.Errorf("ambiguous: exit %d %s", code, ta.errb)
	}
	if code := ta.run("show"); code != ExitUsage {
		t.Errorf("no device and no last: exit %d", code)
	}
}

func TestShowHidesPassword(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	f.addDevice("box", nil)
	out := ta.mustRun(t, "show", "box")
	if strings.Contains(out, "pw-box") || !strings.Contains(out, "ssh -p 40000") {
		t.Errorf("show: %s", out)
	}
	if out := ta.mustRun(t, "show", "box", "--show-password"); !strings.Contains(out, "pw-box") {
		t.Errorf("show-password: %s", out)
	}
	if out := ta.mustRun(t, "password", "show", "box"); out != "pw-box\n" {
		t.Errorf("password show: %q", out)
	}
}

func TestListAndTemplates(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	f.addDevice("one", nil)
	f.addDevice("two", func(d map[string]any) { d["state"], d["ready"] = "running", false })
	out := ta.mustRun(t, "list")
	if !strings.Contains(out, "one") || !strings.Contains(out, "ready") || !strings.Contains(out, "booting") {
		t.Errorf("list: %s", out)
	}
	if out := ta.mustRun(t, "ls", "-q"); len(strings.Fields(out)) != 2 {
		t.Errorf("ls -q: %q", out)
	}
	out = ta.mustRun(t, "list", "--json")
	var arr []map[string]any
	if json.Unmarshal([]byte(out), &arr) != nil || len(arr) != 2 {
		t.Errorf("list --json: %s", out)
	}
	if out := ta.mustRun(t, "templates", "--family", "windows"); !strings.Contains(out, "win11-pro") || strings.Contains(out, "debian-13") {
		t.Errorf("templates: %s", out)
	}
}

func TestPowerExtendRm(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	d := f.addDevice("box", nil)
	ta.mustRun(t, "stop", "box", "--wait")
	if r := f.last("PATCH", "/api/devices/"); r.Body["power"] != "stopped" {
		t.Errorf("stop body %v", r.Body)
	}
	ta.mustRun(t, "restart", "box", "--wait")
	if r := f.last("PATCH", "/api/devices/"); r.Body["power"] != "running" {
		t.Errorf("restart body %v", r.Body)
	}

	// created 1h ago, expires in 3h -> +2h = 6h from creation.
	ta.mustRun(t, "extend", "box", "2h")
	if r := f.last("PATCH", "/api/devices/"); r.Body["ttl_hours"] != 6.0 {
		t.Errorf("extend body %v", r.Body)
	}

	if code := ta.run("rm", "box"); code != ExitUsage {
		t.Errorf("rm without terminal: exit %d", code)
	}
	ta.terminal = true
	ta.Stdin = strings.NewReader("n\n")
	if code := ta.run("rm", "box"); code != ExitError {
		t.Errorf("rm declined: exit %d", code)
	}
	ta.mustRun(t, "rm", "box", "--yes", "--wait")
	if _, ok := f.devices[d["id"].(string)]; ok {
		t.Error("device not deleted")
	}
	if code := ta.run("rm", "box", "--yes"); code != ExitNotFound {
		t.Errorf("rm missing: exit %d", code)
	}
	ta.mustRun(t, "rm", "box", "--yes", "--ignore-missing")
}

func TestLastDeviceClearedOnRm(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	ta.mustRun(t, "create", "debian-13", "--ttl", "1h", "--quiet")
	ta.mustRun(t, "rm", "-y")
	cfg, _ := ta.loadConfig()
	if len(cfg.LastDevice) != 0 {
		t.Errorf("last device kept: %v", cfg.LastDevice)
	}
}

func TestBackups(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	f.addDevice("box", nil)
	out := ta.mustRun(t, "backup", "create", "box", "--name", "before", "--wait")
	if !strings.Contains(out, "is ready (1234 MB)") {
		t.Errorf("backup create: %s", out)
	}
	if out := ta.mustRun(t, "backup", "list", "box"); !strings.Contains(out, "before") || !strings.Contains(out, "ready") {
		t.Errorf("backup list: %s", out)
	}
	ta.mustRun(t, "backup", "restore", "box", "before", "--yes", "--wait")
	if r := f.last("POST", "/api/devices/"); !strings.HasSuffix(r.Path, "/restore") {
		t.Errorf("restore request %s", r.Path)
	}
	ta.mustRun(t, "backup", "schedule", "box", "--every", "1d", "--keep", "3")
	if r := f.last("PUT", "/api/devices/"); r.Body["interval_hours"] != 24.0 || r.Body["keep"] != 3.0 {
		t.Errorf("schedule body %v", r.Body)
	}
	if code := ta.run("backup", "restore", "box", "nope", "--yes"); code != ExitNotFound {
		t.Errorf("unknown backup: exit %d", code)
	}
}

func TestPasswordReset(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	f.addDevice("box", nil)
	if out := ta.mustRun(t, "password", "reset", "box", "--wait"); out != "newpass\n" {
		t.Errorf("reset: %q", out)
	}
}

func TestRDPAndVNC(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	f.addDevice("win", nil)
	out := ta.mustRun(t, "rdp", "win")
	if !strings.Contains(out, "win.tb.example:40001") || !strings.Contains(out, "pw-win") {
		t.Errorf("rdp: %s", out)
	}
	ta.mustRun(t, "rdp", "win", "--open")
	if len(ta.opened) != 1 || !strings.HasSuffix(ta.opened[0], ".rdp") {
		t.Errorf("opened %v", ta.opened)
	}
	os.Remove(ta.opened[0])
	if code := ta.run("vnc", "win"); code != ExitConflict {
		t.Errorf("vnc without service: exit %d", code)
	}
}

func TestVersion(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	out := ta.mustRun(t, "version")
	if !strings.Contains(out, "tb dev") || !strings.Contains(out, "server 1.2.3") {
		t.Errorf("version: %s", out)
	}
	// Works without any configuration too.
	if code := newTestApp(t, nil).run("version"); code != 0 {
		t.Errorf("exit %d", code)
	}
}

func TestUnknownCommandAndHelp(t *testing.T) {
	ta := newTestApp(t, nil)
	if code := ta.run("frobnicate"); code != ExitUsage {
		t.Errorf("exit %d", code)
	}
	if code := ta.run("help", "create"); code != 0 || !strings.Contains(ta.errb.String(), "--ttl") && !strings.Contains(ta.errb.String(), "-ttl") {
		t.Errorf("help create: exit %d %s", code, ta.errb)
	}
	if code := ta.run("create", "-h"); code != 0 {
		t.Errorf("create -h: exit %d", code)
	}
}

func TestParseInterspersed(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	ttl := fs.String("ttl", "", "")
	wait := fs.Bool("wait", false, "")
	pos, rest, err := parse(fs, []string{"debian-13", "--ttl", "4h", "extra", "--wait", "--", "uname", "--ttl"})
	if err != nil {
		t.Fatal(err)
	}
	if *ttl != "4h" || !*wait || !slices.Equal(pos, []string{"debian-13", "extra"}) || !slices.Equal(rest, []string{"uname", "--ttl"}) {
		t.Errorf("ttl=%q wait=%v pos=%v rest=%v", *ttl, *wait, pos, rest)
	}
}

func TestParseDurationAndSizes(t *testing.T) {
	durations := map[string]time.Duration{"4h": 4 * time.Hour, "90m": 90 * time.Minute, "2d": 48 * time.Hour,
		"1w": 7 * 24 * time.Hour, "1d12h": 36 * time.Hour, "3": 3 * time.Hour, "1.5h": 90 * time.Minute}
	for in, want := range durations {
		if got, err := parseDuration(in); err != nil || got != want {
			t.Errorf("parseDuration(%q) = %v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "h", "4x", "-1", "4h-"} {
		if _, err := parseDuration(bad); err == nil {
			t.Errorf("parseDuration(%q) accepted", bad)
		}
	}
	ttls := map[string]int{"90m": 2, "4h": 4, "never": 0, "0": 0, "1m": 1}
	for in, want := range ttls {
		if got, err := ttlHours(in); err != nil || got != want {
			t.Errorf("ttlHours(%q) = %d, %v", in, got, err)
		}
	}
	type sz struct {
		in   string
		unit int64
		want int
	}
	for _, c := range []sz{{"4G", 1, 4096}, {"512M", 1, 512}, {"2048", 1, 2048}, {"4GiB", 1, 4096}, {"1.5g", 1, 1536},
		{"30G", 1024, 30}, {"30", 1024, 30}, {"1T", 1024, 1024}, {"500M", 1024, 1}} {
		if got, err := parseSize(c.in, c.unit); err != nil || got != c.want {
			t.Errorf("parseSize(%q, %d) = %d, %v", c.in, c.unit, got, err)
		}
	}
	for _, bad := range []string{"", "G", "x4", "-1G"} {
		if _, err := parseSize(bad, 1); err == nil {
			t.Errorf("parseSize(%q) accepted", bad)
		}
	}
}

func TestNewTTL(t *testing.T) {
	created := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	exp := created.Add(4 * time.Hour)
	d := &Device{Name: "x", CreatedAt: created, ExpiresAt: &exp}
	now := created.Add(time.Hour)
	if h, _ := newTTL(d, 2*time.Hour, now, false); h != 6 {
		t.Errorf("extend from expiry = %d", h)
	}
	if h, _ := newTTL(d, 2*time.Hour, now, true); h != 3 {
		t.Errorf("extend from now = %d", h)
	}
	// Already expired: counted from now.
	if h, _ := newTTL(d, 30*time.Minute, created.Add(10*time.Hour), false); h != 11 {
		t.Errorf("expired = %d", h)
	}
	d.ExpiresAt = nil
	if _, err := newTTL(d, time.Hour, now, false); exitCode(err) != ExitConflict {
		t.Errorf("no expiry: %v", err)
	}
}

func TestServiceHost(t *testing.T) {
	cases := map[string]string{
		"ssh -p 40000 tossbox@box.example.com": "box.example.com",
		"box.example.com:40001":                "box.example.com",
		"http://box.example.com":               "box.example.com",
		"https://100.64.0.1:40003/path":        "100.64.0.1",
		"adb connect 10.0.0.5:40004":           "10.0.0.5",
	}
	for in, want := range cases {
		if got := (Service{Connect: in}).Host(); got != want {
			t.Errorf("Host(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestShellJoin(t *testing.T) {
	got := shellJoin([]string{"ssh", "-o", "UserKnownHostsFile=/a b/c", "it's"})
	if want := `ssh -o 'UserKnownHostsFile=/a b/c' 'it'\''s'`; got != want {
		t.Errorf("got %s", got)
	}
}
