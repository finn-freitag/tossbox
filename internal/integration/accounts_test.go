package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"github.com/finn-freitag/tossbox/internal/config"
	"github.com/finn-freitag/tossbox/internal/core"
	"github.com/finn-freitag/tossbox/internal/notify"
	"github.com/finn-freitag/tossbox/internal/store"
	"github.com/google/uuid"
)

var csrf = map[string]string{"X-Tossbox-CSRF": "1"}

// user is a logged-in API client.
type user struct {
	e    *env
	c    *http.Client
	id   string
	name string
}

func (u *user) do(method, path string, body, out any) int {
	u.e.t.Helper()
	return u.e.doWith(u.c, method, path, body, out, csrf)
}

func (e *env) newUser(name string, quota map[string]any, extra map[string]any) *user {
	e.t.Helper()
	req := map[string]any{"username": name, "password": "password-" + name, "quota": quota}
	for k, v := range extra {
		req[k] = v
	}
	var v struct{ ID string }
	if code := e.do("POST", "/api/users", req, &v); code != 201 {
		e.t.Fatalf("create user %s: %d", name, code)
	}
	return e.login(name, "password-"+name)
}

func (e *env) login(name, password string) *user {
	e.t.Helper()
	jar, _ := cookiejar.New(nil)
	u := &user{e: e, c: &http.Client{Jar: jar}, name: name}
	var me struct{ ID string }
	if code := u.do("POST", "/api/auth/login", map[string]string{"username": name, "password": password}, &me); code != 200 {
		e.t.Fatalf("login %s: %d", name, code)
	}
	u.id = me.ID
	return u
}

// startNode enrolls and connects a fake agent whose messages are drained.
func (e *env) startNode() *agent {
	e.t.Helper()
	var nodeRes struct {
		EnrollmentToken string `json:"enrollment_token"`
	}
	if code := e.do("POST", "/api/nodes", map[string]string{"name": "homelab", "address": "127.0.0.1"}, &nodeRes); code != 201 {
		e.t.Fatalf("create node: %d", code)
	}
	ag, err := enrollAgent(e.t, e.grpcAddr, nodeRes.EnrollmentToken)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := ag.connect(e.grpcAddr, nil); err != nil {
		e.t.Fatal(err)
	}
	in := ag.in
	go func() {
		for range in {
		}
	}()
	return ag
}

// ownerArtifacts inserts an off-node backup and a personal template of a
// device's owner and returns their ids.
func (e *env) ownerArtifacts(t *testing.T, ownerID, deviceID string) (string, string) {
	t.Helper()
	ctx := context.Background()
	a := &store.Artifact{ID: uuid.NewString(), Kind: store.ArtifactKindBackup, Purpose: store.ArtifactPurposeBackup,
		OwnerID: ownerID, Driver: "docker", SourceDeviceID: deviceID, Name: "owner's off-node backup"}
	if err := e.store.InsertArtifact(ctx, a); err != nil {
		t.Fatal(err)
	}
	ut := &store.UserTemplate{ID: uuid.NewString(), OwnerID: ownerID, Name: "owner's template", BasedOnTemplateID: "debian-13",
		Driver: "docker", Family: "linux", SourceDeviceID: deviceID, CaptureID: uuid.NewString()}
	img := &store.Artifact{ID: uuid.NewString(), Kind: store.ArtifactKindImage, Purpose: store.ArtifactPurposeTemplate,
		OwnerID: ownerID, Driver: "docker", SourceDeviceID: deviceID, Name: ut.Name}
	if err := e.store.InsertUserTemplate(ctx, ut, img); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.FinishUserTemplate(ctx, ut.ID, store.TemplateReady, "", "x86_64", "", 10); err != nil {
		t.Fatal(err)
	}
	return a.ID, ut.ID
}

type deviceJSON struct {
	ID       string
	Name     string
	Access   string
	Shared   bool
	TTLHours int `json:"ttl_hours"`
	Services []struct {
		Name, Username, Password, Connect string
	}
	Shares []struct {
		UserID   string `json:"user_id"`
		Username string
		Role     string
	}
	Backups struct {
		Items []struct{ ID string }
	}
}

func TestSharingAuthorization(t *testing.T) {
	e := setup(t, func(c *config.Config, _ *core.Deps) {
		c.GuacamoleURL, c.GuacamoleJSONSecret = "https://guac.example.com/guacamole", "00112233445566778899aabbccddeeff"
	})
	e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil)
	ag := e.startNode()
	_ = ag

	alice := e.newUser("alice", map[string]any{"max_ttl_hours": 6, "max_machines": 1}, nil)
	bob := e.newUser("bob", nil, nil)     // viewer
	carol := e.newUser("carol", nil, nil) // user
	dave := e.newUser("dave", nil, nil)   // manager
	eve := e.newUser("eve", nil, nil)     // nothing

	var dev deviceJSON
	if code := alice.do("POST", "/api/devices", map[string]any{"name": "shared box", "template_id": "debian-13", "ttl_hours": 4}, &dev); code != 201 {
		t.Fatalf("create: %d", code)
	}
	id := dev.ID
	p := "/api/devices/" + id

	// Only the owner (or an admin) shares.
	for _, c := range []struct {
		who  *user
		name string
		role string
		want int
	}{
		{alice, "bob", "viewer", 200}, {alice, "carol", "user", 200}, {alice, "dave", "manager", 200},
		{alice, "alice", "viewer", 400}, {alice, "nobody", "viewer", 404}, {alice, "eve", "owner", 400},
		{eve, "eve", "manager", 404},
	} {
		if code := c.who.do("POST", p+"/shares", map[string]string{"username": c.name, "role": c.role}, nil); code != c.want {
			t.Fatalf("%s shares with %s as %s: %d, want %d", c.who.name, c.name, c.role, code, c.want)
		}
	}
	if code := dave.do("POST", p+"/shares", map[string]string{"username": "eve", "role": "viewer"}, nil); code != 403 {
		t.Fatalf("manager re-shares: %d", code)
	}

	// Views per role.
	for _, c := range []struct {
		who      *user
		access   string
		password bool
	}{{alice, "owner", true}, {bob, "viewer", false}, {carol, "user", true}, {dave, "manager", true}} {
		var v deviceJSON
		if code := c.who.do("GET", p, nil, &v); code != 200 || v.Access != c.access || (v.Services[0].Password != "") != c.password ||
			(c.access != "owner") != v.Shared {
			t.Fatalf("%s view: %d %+v", c.who.name, code, v)
		}
		if c.access == "viewer" && (v.Services[0].Connect != "" || v.Services[0].Username != "") {
			t.Fatalf("viewer sees connection info: %+v", v.Services)
		}
		if (len(v.Shares) == 3) != (c.access == "owner") {
			t.Fatalf("%s sees shares: %+v", c.who.name, v.Shares)
		}
		var list []deviceJSON
		c.who.do("GET", "/api/devices", nil, &list)
		if len(list) != 1 || list[0].ID != id || list[0].Access != c.access || (list[0].Services[0].Password != "") != c.password {
			t.Fatalf("%s list: %+v", c.who.name, list)
		}
	}
	// Live updates: recipients get role-adapted views.
	bobEvents := bob.sse(t)
	if code := alice.do("PATCH", p, map[string]any{"power": "stopped"}, nil); code != 200 {
		t.Fatalf("power: %d", code)
	}
	ev := bobEvents.next(t, "device")
	if !strings.Contains(ev, `"access":"viewer"`) || !strings.Contains(ev, `"shared":true`) || strings.Contains(ev, dev.Services[0].Password) {
		t.Fatalf("viewer event: %s", ev)
	}
	var evList []deviceJSON
	if eve.do("GET", "/api/devices", nil, &evList); len(evList) != 0 {
		t.Fatalf("eve sees devices: %+v", evList)
	}

	// Per-user objects of the owner: a backup on the node, an off-node
	// backup and a personal template (rows inserted directly: the old test
	// agent can't export).
	if code := alice.do("POST", p+"/backups", map[string]string{"name": "owner's"}, &dev); code != 202 || len(dev.Backups.Items) != 1 {
		t.Fatalf("owner backup: %d", code)
	}
	bid := dev.Backups.Items[0].ID
	offNode, userTpl := e.ownerArtifacts(t, alice.id, id)

	// The authorization matrix: status per caller (bob=viewer, carol=user,
	// dave=manager, eve=stranger). Requests that pass authorization may
	// still fail validation; what matters is 403/404 vs the rest.
	type req struct {
		method, path string
		body         any
	}
	matrix := []struct {
		r                     req
		viewer, usr, mgr, str int
	}{
		{req{"GET", p, nil}, 200, 200, 200, 404},
		{req{"GET", p + "/ssh-config", nil}, 403, 200, 200, 404},
		{req{"GET", p + "/rdp", nil}, 403, 404, 404, 404}, // no rdp service: 404 after authorization
		{req{"POST", p + "/guacamole", map[string]string{"service": "ssh"}}, 403, 200, 200, 404},
		{req{"PATCH", p, map[string]any{"power": "running"}}, 403, 200, 200, 404},
		{req{"PATCH", p, map[string]any{"name": "renamed"}}, 403, 403, 200, 404},
		{req{"PATCH", p, map[string]any{"allowlist": []string{"10.0.0.0/8"}}}, 403, 403, 200, 404},
		{req{"PATCH", p, map[string]any{"ttl_hours": 5}}, 403, 403, 403, 404},
		{req{"POST", p + "/extend", map[string]any{"hours": 1}}, 403, 403, 200, 404},
		{req{"POST", p + "/reset-password", nil}, 403, 403, 200, 404},
		{req{"POST", p + "/backups", map[string]string{"name": "b1"}}, 403, 403, 202, 404},
		{req{"PUT", p + "/backup-schedule", map[string]any{"interval_hours": 24, "keep": 3}}, 403, 403, 200, 404},
		{req{"POST", p + "/backups/00000000-0000-0000-0000-000000000000/restore", nil}, 403, 403, 404, 404},
		{req{"DELETE", p + "/backups/00000000-0000-0000-0000-000000000000", nil}, 403, 403, 404, 404},
		// Endpoints of off-node backups, templates, resize and moves.
		{req{"POST", p + "/backups/" + bid + "/export", nil}, 403, 403, 409, 404}, // no export support: 409 after authorization
		{req{"POST", p + "/backups/00000000-0000-0000-0000-000000000000/export", nil}, 403, 403, 404, 404},
		{req{"PUT", p + "/backup-schedule", map[string]any{"interval_hours": 24, "keep": 3, "export": true}}, 403, 403, 409, 404},
		{req{"POST", p + "/save-as-template", map[string]string{"name": "mine"}}, 403, 403, 403, 404},
		{req{"POST", p + "/resize", map[string]any{"ram_mb": 2048}}, 403, 403, 403, 404},
		{req{"POST", p + "/move", map[string]any{}}, 403, 403, 403, 403}, // admins only
		{req{"GET", "/api/backups/" + offNode, nil}, 404, 404, 404, 404},
		{req{"GET", "/api/backups/" + offNode + "/download", nil}, 404, 404, 404, 404},
		{req{"POST", "/api/backups/" + offNode + "/restore", map[string]any{"name": "stolen"}}, 404, 404, 404, 404},
		{req{"PATCH", "/api/backups/" + offNode, map[string]any{"name": "x"}}, 404, 404, 404, 404},
		{req{"DELETE", "/api/backups/" + offNode, nil}, 404, 404, 404, 404},
		{req{"GET", "/api/user-templates/" + userTpl, nil}, 404, 404, 404, 404},
		{req{"PATCH", "/api/user-templates/" + userTpl, map[string]any{"name": "x"}}, 404, 404, 404, 404},
		{req{"DELETE", "/api/user-templates/" + userTpl, nil}, 404, 404, 404, 404},
		{req{"GET", "/api/moves", nil}, 403, 403, 403, 403},
		{req{"GET", p + "/shares", nil}, 403, 403, 403, 404},
		{req{"POST", p + "/shares", map[string]string{"username": "eve", "role": "viewer"}}, 403, 403, 403, 404},
		{req{"DELETE", p + "/shares/" + alice.id, nil}, 403, 403, 403, 404}, // only own shares (leave)
		{req{"DELETE", p, nil}, 403, 403, 403, 404},
	}
	for _, m := range matrix {
		for _, c := range []struct {
			who  *user
			want int
		}{{bob, m.viewer}, {carol, m.usr}, {dave, m.mgr}, {eve, m.str}} {
			if code := c.who.do(m.r.method, m.r.path, m.r.body, nil); code != c.want {
				t.Errorf("%s %s %s: %d, want %d", c.who.name, m.r.method, m.r.path, code, c.want)
			}
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	// Extending respects the owner's max TTL (6 h): 4 + 1 (above) = 5.
	var v deviceJSON
	if code := dave.do("POST", p+"/extend", map[string]any{"hours": 2}, nil); code != 422 {
		t.Fatalf("extend beyond max ttl: %d", code)
	}
	if code := dave.do("POST", p+"/extend", map[string]any{"hours": 1}, &v); code != 200 || v.TTLHours != 6 || v.Access != "manager" {
		t.Fatalf("extend: %d %+v", code, v)
	}
	if code := dave.do("POST", p+"/extend", map[string]any{"hours": 0}, nil); code != 400 {
		t.Fatalf("extend 0: %d", code)
	}
	// Admins may go beyond it.
	if code := e.do("POST", p+"/extend", map[string]any{"hours": 2}, &v); code != 200 || v.TTLHours != 8 || v.Access != "admin" {
		t.Fatalf("admin extend: %d %+v", code, v)
	}

	// Shared devices count against the owner's quota only.
	var me struct {
		Usage struct{ Machines int }
	}
	if alice.do("GET", "/api/auth/me", nil, &me); me.Usage.Machines != 1 {
		t.Fatalf("owner usage: %+v", me)
	}
	if dave.do("GET", "/api/auth/me", nil, &me); me.Usage.Machines != 0 {
		t.Fatalf("recipient usage: %+v", me)
	}

	// Changing a role, leaving and removing shares.
	if code := alice.do("POST", p+"/shares", map[string]string{"username": "bob", "role": "user"}, nil); code != 200 {
		t.Fatalf("change role: %d", code)
	}
	if code := bob.do("GET", p+"/ssh-config", nil, nil); code != 200 {
		t.Fatalf("after upgrade: %d", code)
	}
	if code := bob.do("DELETE", p+"/shares/"+bob.id, nil, nil); code != 204 {
		t.Fatalf("leave: %d", code)
	}
	if code := bob.do("GET", p, nil, nil); code != 404 {
		t.Fatalf("after leaving: %d", code)
	}
	if code := alice.do("DELETE", p+"/shares/"+carol.id, nil, nil); code != 204 {
		t.Fatalf("unshare: %d", code)
	}
	if code := carol.do("GET", p, nil, nil); code != 404 {
		t.Fatalf("after unshare: %d", code)
	}
	var shares []struct{ Username, Role string }
	if code := alice.do("GET", p+"/shares", nil, &shares); code != 200 || len(shares) != 1 || shares[0].Username != "dave" {
		t.Fatalf("shares: %d %+v", code, shares)
	}
	// Only the owner deletes; deleting removes the device for recipients.
	if code := alice.do("DELETE", p, nil, nil); code != 202 {
		t.Fatalf("owner delete: %d", code)
	}
}

// ---------------------------------------------------------------- notifications

type hookEvent struct {
	Event   string
	Title   string
	Device  struct{ ID, URL string }
	Actions map[string]string
}

type hookSink struct {
	mu     sync.Mutex
	events []hookEvent
	sigs   []string
	bodies [][]byte
}

func (h *hookSink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var ev hookEvent
	json.Unmarshal(b, &ev)
	h.mu.Lock()
	h.events = append(h.events, ev)
	h.sigs = append(h.sigs, r.Header.Get("X-Tossbox-Signature"))
	h.bodies = append(h.bodies, b)
	h.mu.Unlock()
}

func (h *hookSink) count(typ string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, e := range h.events {
		if e.Event == typ {
			n++
		}
	}
	return n
}

func (h *hookSink) last(typ string) hookEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.events) - 1; i >= 0; i-- {
		if h.events[i].Event == typ {
			return h.events[i]
		}
	}
	return hookEvent{}
}

func TestNotificationsAndExtendLinks(t *testing.T) {
	e := setup(t, func(c *config.Config, d *core.Deps) {
		c.PublicURL = "https://tb.example.com"
		d.NotifyRetryDelays = []time.Duration{}
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	e.svc.Notifier().Start(ctx)
	sink := &hookSink{}
	hook := httptestServer(t, sink)

	e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil)
	ag := e.startNode()

	// Channel validation.
	for _, bad := range []map[string]any{
		{"name": "x", "type": "webhook", "config": map[string]string{"url": "ftp://example.com"}},
		{"name": "x", "type": "webhook", "config": map[string]string{"url": "http://169.254.169.254/"}},
		{"name": "x", "type": "email", "config": map[string]string{"address": "a@example.com"}}, // no SMTP configured
		{"name": "x", "type": "ntfy", "config": map[string]string{"topic": "a/b"}},
		{"name": "x", "type": "webhook", "config": map[string]string{"url": hook}, "events": []string{"nope"}},
		{"name": "", "type": "webhook", "config": map[string]string{"url": hook}},
		{"name": "x", "type": "sms"},
	} {
		if code := e.do("POST", "/api/me/notification-channels", bad, nil); code != 400 {
			t.Fatalf("invalid channel %v: %d", bad, code)
		}
	}
	var ch map[string]any
	code := e.do("POST", "/api/me/notification-channels", map[string]any{"name": "hook", "type": "webhook",
		"config": map[string]string{"url": hook}, "secret": "sig-secret"}, &ch)
	if code != 201 || ch["has_secret"] != true || ch["secret"] != nil || len(ch["events"].([]any)) != len(notify.UserEvents) {
		t.Fatalf("create channel: %d %v", code, ch)
	}
	cid := ch["id"].(string)
	if code := e.do("POST", "/api/me/notification-channels/"+cid+"/test", nil, &ch); code != 200 || ch["last_sent_at"] == nil {
		t.Fatalf("test: %d %v", code, ch)
	}
	if sink.count("test") != 1 {
		t.Fatal("test event not delivered")
	}
	sink.mu.Lock()
	sig, body := sink.sigs[0], sink.bodies[0]
	sink.mu.Unlock()
	if want := hmacHex("sig-secret", body); sig != "sha256="+want {
		t.Fatalf("signature %q, want sha256=%s", sig, want)
	}
	// Another user can't see or use it; global channels are admin-only.
	bob := e.newUser("bob", nil, nil)
	if code := bob.do("POST", "/api/me/notification-channels/"+cid+"/test", nil, nil); code != 404 {
		t.Fatalf("foreign channel: %d", code)
	}
	if code := bob.do("GET", "/api/notification-channels", nil, nil); code != 403 {
		t.Fatalf("global channels as user: %d", code)
	}
	var bl []any
	if bob.do("GET", "/api/me/notification-channels", nil, &bl); len(bl) != 0 {
		t.Fatalf("bob's channels: %v", bl)
	}
	// Users may not subscribe to admin events.
	if code := bob.do("POST", "/api/me/notification-channels", map[string]any{"name": "x", "type": "webhook",
		"config": map[string]string{"url": hook}, "events": []string{"node.offline"}}, nil); code != 400 {
		t.Fatalf("user subscribes node.offline: %d", code)
	}

	// Ready: once per create.
	var dev deviceJSON
	if code := e.do("POST", "/api/devices", map[string]any{"name": "notify me", "template_id": "debian-13", "ttl_hours": 1}, &dev); code != 201 {
		t.Fatalf("create: %d", code)
	}
	ag.status(dev.ID, agentv1.DeviceState_DEVICE_STATE_RUNNING, true)
	ag.status(dev.ID, agentv1.DeviceState_DEVICE_STATE_RUNNING, true)
	eventually(t, "device.ready", func() bool { return sink.count("device.ready") == 1 })

	// Expires soon (TTL 1 h, default lead 60 min): once per deadline.
	e.svc.NotifyExpiring(ctx)
	e.svc.NotifyExpiring(ctx)
	eventually(t, "device.expiring", func() bool { return sink.count("device.expiring") == 1 })
	exp := sink.last("device.expiring")
	if exp.Device.URL != "https://tb.example.com/devices/"+dev.ID || !strings.HasPrefix(exp.Actions["extend_1h"], "https://tb.example.com/action/extend?t=") {
		t.Fatalf("expiring event: %+v", exp)
	}
	link, _ := url.Parse(exp.Actions["extend_1h"])
	actionURL := e.api.URL + "/action/extend?" + link.RawQuery

	// The link: GET only shows a confirmation page, POST extends once.
	resp, err := http.Get(actionURL)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(page), `method="post"`) {
		t.Fatalf("confirmation page: %d %s", resp.StatusCode, page)
	}
	var v deviceJSON
	if e.do("GET", "/api/devices/"+dev.ID, nil, &v); v.TTLHours != 1 {
		t.Fatalf("GET changed the device: %+v", v)
	}
	resp, err = http.Post(actionURL, "application/x-www-form-urlencoded", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("extend link: %d", resp.StatusCode)
	}
	if e.do("GET", "/api/devices/"+dev.ID, nil, &v); v.TTLHours != 2 {
		t.Fatalf("not extended: %+v", v)
	}
	resp, _ = http.Post(actionURL, "application/x-www-form-urlencoded", nil)
	resp.Body.Close()
	if resp.StatusCode != 409 {
		t.Fatalf("link reused: %d", resp.StatusCode)
	}
	tampered := strings.Replace(actionURL, "t=", "t=x", 1)
	resp, _ = http.Post(tampered, "application/x-www-form-urlencoded", nil)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("tampered link: %d", resp.StatusCode)
	}

	// Extending re-arms the warning: with a 3 h lead the new deadline warns again.
	if code := e.do("PUT", "/api/me/notification-settings", map[string]any{"expiry_lead_minutes": 180}, nil); code != 200 {
		t.Fatalf("settings: %d", code)
	}
	if code := e.do("PUT", "/api/me/notification-settings", map[string]any{"expiry_lead_minutes": -1}, nil); code != 400 {
		t.Fatalf("invalid settings: %d", code)
	}
	e.svc.NotifyExpiring(ctx)
	eventually(t, "second device.expiring", func() bool { return sink.count("device.expiring") == 2 })

	// Failed, backups.
	ag.status(dev.ID, agentv1.DeviceState_DEVICE_STATE_FAILED, false)
	eventually(t, "device.failed", func() bool { return sink.count("device.failed") == 1 })
	if code := e.do("POST", "/api/devices/"+dev.ID+"/backups", map[string]string{"name": "b"}, &v); code != 202 || len(v.Backups.Items) != 1 {
		t.Fatalf("backup: %d", code)
	}
	ag.backups = []*agentv1.BackupStatus{{BackupId: v.Backups.Items[0].ID, State: agentv1.BackupState_BACKUP_STATE_READY, SizeMb: 10, CreatedUnix: time.Now().Unix()}}
	ag.status(dev.ID, agentv1.DeviceState_DEVICE_STATE_RUNNING, true)
	ag.status(dev.ID, agentv1.DeviceState_DEVICE_STATE_RUNNING, true)
	eventually(t, "backup.created", func() bool { return sink.count("backup.created") == 1 })
	// Ready was sent already for this device.
	time.Sleep(100 * time.Millisecond)
	if n := sink.count("device.ready"); n != 1 {
		t.Fatalf("device.ready sent %d times", n)
	}

	// Disabled channels get nothing; deleting notifies.
	if code := e.do("PATCH", "/api/me/notification-channels/"+cid, map[string]any{"events": []string{"device.deleted"}}, nil); code != 200 {
		t.Fatalf("patch channel: %d", code)
	}
	if code := e.do("DELETE", "/api/devices/"+dev.ID, nil, nil); code != 202 {
		t.Fatalf("delete: %d", code)
	}
	eventually(t, "device.deleted", func() bool { return sink.count("device.deleted") == 1 })

	// Global admin channel.
	if code := e.do("POST", "/api/notification-channels", map[string]any{"name": "ops", "type": "ntfy",
		"config": map[string]string{"server": hook, "topic": "ops"}, "events": []string{"node.offline"}}, &ch); code != 201 || ch["global"] != true {
		t.Fatalf("global channel: %d %v", code, ch)
	}
	if code := e.do("DELETE", "/api/me/notification-channels/"+ch["id"].(string), nil, nil); code != 404 {
		t.Fatalf("global channel via /me: %d", code)
	}
	if code := e.do("DELETE", "/api/notification-channels/"+ch["id"].(string), nil, nil); code != 204 {
		t.Fatalf("delete global channel: %d", code)
	}
	if code := e.do("DELETE", "/api/me/notification-channels/"+cid, nil, nil); code != 204 {
		t.Fatalf("delete channel: %d", code)
	}
}

type sseStream struct {
	lines chan string
}

// sse subscribes to /api/events.
func (u *user) sse(t *testing.T) *sseStream {
	t.Helper()
	req, _ := http.NewRequest("GET", u.e.api.URL+"/api/events", nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	resp, err := u.c.Do(req.WithContext(ctx))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("sse: %v", err)
	}
	s := &sseStream{lines: make(chan string, 100)}
	go func() {
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			s.lines <- sc.Text()
		}
		close(s.lines)
	}()
	return s
}

// next returns the data of the next event of a type.
func (s *sseStream) next(t *testing.T, typ string) string {
	t.Helper()
	want := false
	timeout := time.After(5 * time.Second)
	for {
		select {
		case l, ok := <-s.lines:
			if !ok {
				t.Fatal("sse closed")
			}
			if strings.HasPrefix(l, "event: ") {
				want = l == "event: "+typ
			} else if want && strings.HasPrefix(l, "data: ") {
				return strings.TrimPrefix(l, "data: ")
			}
		case <-timeout:
			t.Fatalf("no %s event", typ)
		}
	}
}
