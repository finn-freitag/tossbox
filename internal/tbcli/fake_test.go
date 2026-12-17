package tbcli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "tbt_secret"

// fakeAPI is an in-memory imitation of the Tossbox REST API.
type fakeAPI struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	tokens     map[string]string // token -> token id
	sshKeys    []string
	devices    map[string]map[string]any
	order      []string
	nextID     int
	readyAfter int // GETs of a device until it becomes ready
	polls      map[string]int
	failOn     map[string]*apiErr // "METHOD /path" -> error
	// failPreempt answers a start without "preempt" with 409 no_capacity
	// and a candidate list.
	failPreempt *apiErr
	requests    []recorded
	more        fakeMore
}

type apiErr struct {
	status int
	code   string
	msg    string
}

type recorded struct {
	Method, Path string
	Body         map[string]any
	Header       http.Header
}

func newFakeAPI(t *testing.T) *fakeAPI {
	f := &fakeAPI{t: t, tokens: map[string]string{testToken: "tok-1"}, devices: map[string]map[string]any{},
		polls: map[string]int{}, failOn: map[string]*apiErr{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) last(method, prefix string) *recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.requests) - 1; i >= 0; i-- {
		if f.requests[i].Method == method && strings.HasPrefix(f.requests[i].Path, prefix) {
			return &f.requests[i]
		}
	}
	return nil
}

func (f *fakeAPI) addDevice(name string, mut func(d map[string]any)) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addDeviceLocked(name, "debian-13", mut)
}

func (f *fakeAPI) addDeviceLocked(name, tpl string, mut func(d map[string]any)) map[string]any {
	f.nextID++
	id := fmt.Sprintf("%08x-0000-4000-8000-%012x", 0xabc00000+f.nextID, f.nextID)
	host := strings.ToLower(name)
	created := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	exp := created.Add(4 * time.Hour)
	d := map[string]any{
		"id": id, "name": name, "hostname": host, "fqdn": host + ".tb.example",
		"owner":     map[string]any{"id": "u1", "username": "finn"},
		"node":      map[string]any{"id": "n1", "name": "homelab"},
		"driver":    "libvirt",
		"template":  map[string]any{"id": tpl, "name": "Debian 13", "family": "linux"},
		"resources": map[string]any{"vcpus": 2, "cpu_cap_percent": 0, "ram_mb": 2048, "storage_gb": 20},
		"power":     "running", "state": "running", "ready": true, "status_message": "",
		"exposure": "public", "network_policy": "internet",
		"services": []any{
			map[string]any{"name": "ssh", "port": 40000, "internal_port": 22, "username": "tossbox", "password": "pw-" + name,
				"connect": "ssh -p 40000 tossbox@" + host + ".tb.example"},
			map[string]any{"name": "rdp", "port": 40001, "internal_port": 3389, "username": "tossbox", "password": "pw-" + name,
				"connect": host + ".tb.example:40001"},
		},
		"ttl_hours": 5, "expires_at": exp.Format(time.RFC3339), "created_at": created.Format(time.RFC3339),
		"password_reset": map[string]any{"supported": true, "pending": false},
		"backups":        map[string]any{"supported": true, "items": []any{}, "schedule": map[string]any{"interval_hours": 0, "keep": 7}, "restore": map[string]any{"pending": false}},
		"future_field":   "kept",
	}
	if mut != nil {
		mut(d)
	}
	f.devices[id] = d
	f.order = append(f.order, id)
	return d
}

func (f *fakeAPI) write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (f *fakeAPI) fail(w http.ResponseWriter, e *apiErr) {
	f.write(w, e.status, map[string]string{"error": e.msg, "code": e.code})
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	rec := recorded{Method: r.Method, Path: r.URL.RequestURI(), Header: r.Header.Clone()}
	if len(body) > 0 {
		json.Unmarshal(body, &rec.Body)
	}
	f.requests = append(f.requests, rec)
	if e := f.failOn[r.Method+" "+r.URL.Path]; e != nil {
		f.fail(w, e)
		return
	}
	path := r.URL.Path
	if path == "/api/info" {
		f.write(w, 200, map[string]any{"version": "1.2.3", "base_domain": "tb.example"})
		return
	}
	if path == "/api/auth/login" && r.Method == http.MethodPost {
		if rec.Body["username"] == "finn" && rec.Body["password"] == "hunter2" {
			http.SetCookie(w, &http.Cookie{Name: "tossbox_session", Value: "sess", Path: "/"})
			f.write(w, 200, map[string]any{"username": "finn"})
		} else {
			f.fail(w, &apiErr{401, "unauthorized", "invalid username or password"})
		}
		return
	}
	// auth
	authed := false
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		_, authed = f.tokens[strings.TrimPrefix(h, "Bearer ")]
	} else if c, err := r.Cookie("tossbox_session"); err == nil && c.Value == "sess" {
		if r.Method != http.MethodGet && r.Header.Get("X-Tossbox-CSRF") != "1" {
			f.fail(w, &apiErr{403, "forbidden", "missing X-Tossbox-CSRF header"})
			return
		}
		authed = true
	}
	if !authed {
		f.fail(w, &apiErr{401, "unauthorized", "invalid API token"})
		return
	}
	if f.moreRoute(w, r, rec) {
		return
	}
	switch {
	case path == "/api/auth/logout":
		w.WriteHeader(204)
	case path == "/api/auth/me":
		f.write(w, 200, map[string]any{"id": "u1", "username": "finn", "role": "user", "ssh_keys": f.sshKeys})
	case path == "/api/me/tokens" && r.Method == http.MethodPost:
		tok := fmt.Sprintf("tbt_new%d", len(f.tokens))
		id := fmt.Sprintf("tok-%d", len(f.tokens)+1)
		f.tokens[tok] = id
		f.write(w, 201, map[string]any{"id": id, "name": rec.Body["name"], "token": tok})
	case strings.HasPrefix(path, "/api/me/tokens/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(path, "/api/me/tokens/")
		for k, v := range f.tokens {
			if v == id {
				delete(f.tokens, k)
			}
		}
		w.WriteHeader(204)
	case path == "/api/templates":
		f.write(w, 200, []any{
			map[string]any{"id": "debian-13", "name": "Debian 13 (Trixie)", "family": "linux", "available_drivers": []string{"libvirt"},
				"default_resources": map[string]any{"vcpus": 2, "ram_mb": 2048, "storage_gb": 20}},
			map[string]any{"id": "win11-pro", "name": "Windows 11 Pro", "family": "windows", "available_drivers": []string{"libvirt"},
				"default_resources": map[string]any{"vcpus": 4, "ram_mb": 8192, "storage_gb": 64}},
		})
	case path == "/api/create-options":
		f.write(w, 200, map[string]any{"nodes": fakeNodes})
	case path == "/api/devices" && r.Method == http.MethodGet:
		out := []any{}
		for _, id := range f.order {
			if d, ok := f.devices[id]; ok {
				out = append(out, d)
			}
		}
		f.write(w, 200, out)
	case path == "/api/devices" && r.Method == http.MethodPost:
		if ttl, _ := rec.Body["ttl_hours"].(float64); ttl == 0 {
			f.fail(w, &apiErr{400, "validation", "devices created via API token need ttl_hours > 0"})
			return
		}
		name, _ := rec.Body["name"].(string)
		tpl, _ := rec.Body["template_id"].(string)
		d := f.addDeviceLocked(name, tpl, func(d map[string]any) {
			d["state"], d["ready"], d["status_message"] = "provisioning", false, "Downloading image"
		})
		f.write(w, 201, d)
	case strings.HasPrefix(path, "/api/devices/"):
		f.deviceRoute(w, r, rec, strings.Split(strings.TrimPrefix(path, "/api/devices/"), "/"))
	default:
		f.fail(w, &apiErr{404, "not_found", "no such endpoint"})
	}
}

func (f *fakeAPI) deviceRoute(w http.ResponseWriter, r *http.Request, rec recorded, parts []string) {
	d, ok := f.devices[parts[0]]
	if !ok {
		f.fail(w, &apiErr{404, "not_found", "device not found"})
		return
	}
	id := parts[0]
	backups := d["backups"].(map[string]any)
	if f.deviceMore(w, r, rec, d, parts) {
		return
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		f.polls[id]++
		if d["state"] == "provisioning" && f.polls[id] >= f.readyAfter {
			d["state"], d["ready"], d["status_message"] = "running", true, ""
		}
		if d["state"] == "stopping" {
			d["state"] = "stopped"
		}
		if r := backups["restore"].(map[string]any); r["pending"] == true {
			r["pending"] = false
		}
		for _, it := range backups["items"].([]any) {
			if b := it.(map[string]any); b["state"] == "pending" {
				b["state"], b["size_mb"] = "ready", 1234
			}
			if b, _ := it.(map[string]any); b["export"] != nil {
				if e := b["export"].(map[string]any); e["state"] == "pending" {
					e["state"] = "ready"
				}
			}
		}
		if pr := d["password_reset"].(map[string]any); pr["pending"] == true {
			pr["pending"] = false
		}
		f.write(w, 200, d)
	case len(parts) == 1 && r.Method == http.MethodPatch:
		if e := f.failPreempt; e != nil && rec.Body["power"] == "running" && rec.Body["preempt"] != true {
			f.write(w, e.status, map[string]any{"error": e.msg, "code": e.code, "preemption": map[string]any{"possible": true, "freed_ram_mb": 4096,
				"candidates": []any{map[string]any{"id": "c1", "name": "scratch", "owner": map[string]any{"username": "finn"}, "priority": "low", "ram_mb": 4096}}}})
			return
		}
		for k, v := range rec.Body {
			d[k] = v
			if k == "power" && v == "stopped" {
				d["state"] = "stopping"
			}
			if k == "power" && v == "running" {
				d["state"], d["ready"] = "running", true
			}
		}
		f.write(w, 200, d)
	case len(parts) == 1 && r.Method == http.MethodDelete:
		delete(f.devices, id)
		w.WriteHeader(202)
	case len(parts) == 2 && parts[1] == "reset-password":
		for _, s := range d["services"].([]any) {
			s.(map[string]any)["password"] = "newpass"
		}
		d["password_reset"].(map[string]any)["pending"] = true
		f.write(w, 200, d)
	case len(parts) == 2 && parts[1] == "rdp":
		w.Header().Set("Content-Type", "application/x-rdp")
		io.WriteString(w, "full address:s:x\r\n")
	case len(parts) == 2 && parts[1] == "backups" && r.Method == http.MethodPost:
		items := backups["items"].([]any)
		name, _ := rec.Body["name"].(string)
		items = append(items, map[string]any{"id": fmt.Sprintf("b%07d-0000-4000-8000-000000000000", len(items)+1), "name": name, "state": "pending",
			"created_at": time.Now().UTC().Format(time.RFC3339)})
		backups["items"] = items
		f.write(w, 202, d)
	case len(parts) == 4 && parts[3] == "restore":
		backups["restore"] = map[string]any{"pending": true, "backup_id": parts[2]}
		f.write(w, 202, d)
	case len(parts) == 2 && parts[1] == "backup-schedule":
		backups["schedule"] = map[string]any{"interval_hours": rec.Body["interval_hours"], "keep": rec.Body["keep"]}
		f.write(w, 200, d)
	default:
		f.fail(w, &apiErr{404, "not_found", "no such endpoint"})
	}
}

// testApp is an App wired to the fake API with captured output.
type testApp struct {
	*App
	out, errb *bytes.Buffer
	env       map[string]string
	execs     []execCall
	execCode  int
	have      map[string]bool // programs found by LookPath
	opened    []string
	terminal  bool
	dir       string
}

type execCall struct {
	name string
	args []string
	env  []string
}

func newTestApp(t *testing.T, f *fakeAPI) *testApp {
	ta := &testApp{out: &bytes.Buffer{}, errb: &bytes.Buffer{}, env: map[string]string{},
		have: map[string]bool{"ssh": true}, dir: t.TempDir()}
	ta.env["TOSSBOX_CONFIG"] = filepath.Join(ta.dir, "tossbox", "config.json")
	if f != nil {
		ta.env["TOSSBOX_URL"] = f.srv.URL
		ta.env["TOSSBOX_TOKEN"] = testToken
	}
	ta.App = &App{
		Stdin: strings.NewReader(""), Stdout: ta.out, Stderr: ta.errb,
		Getenv:        func(k string) string { return ta.env[k] },
		UserConfigDir: func() (string, error) { return ta.dir, nil },
		LookPath: func(p string) (string, error) {
			if ta.have[p] {
				return "/usr/bin/" + p, nil
			}
			return "", os.ErrNotExist
		},
		Exec: func(name string, args, env []string) (int, error) {
			ta.execs = append(ta.execs, execCall{name, args, env})
			return ta.execCode, nil
		},
		Open:            func(target string) error { ta.opened = append(ta.opened, target); return nil },
		StdinIsTerminal: func() bool { return ta.terminal },
		PollInterval:    time.Millisecond,
	}
	ta.ReadSecret = func(q string) (string, error) { return ta.readLine() }
	return ta
}

// run executes tb and returns the exit code; output is in ta.out / ta.errb.
func (ta *testApp) run(args ...string) int {
	ta.out.Reset()
	ta.errb.Reset()
	ta.in = nil
	return ta.Run(args)
}

func (ta *testApp) mustRun(t *testing.T, args ...string) string {
	t.Helper()
	if code := ta.run(args...); code != 0 {
		t.Fatalf("tb %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, ta.out, ta.errb)
	}
	return ta.out.String()
}
