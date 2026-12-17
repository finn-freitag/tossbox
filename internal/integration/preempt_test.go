package integration

import (
	"context"
	"github.com/finn-freitag/tossbox/internal/config"
	"github.com/finn-freitag/tossbox/internal/core"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"github.com/jackc/pgx/v5"
)

// recorder collects the power state of the latest ApplyDevice per device
// that the fake agent receives.
type recorder struct {
	mu    sync.Mutex
	power map[string]agentv1.PowerState
}

func (e *env) startRecordedNode() (*agent, *recorder, string) {
	e.t.Helper()
	var nodeRes struct {
		Node            struct{ ID string }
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
	rec := &recorder{power: map[string]agentv1.PowerState{}}
	in := ag.in
	go func() {
		for m := range in {
			if d := m.GetApplyDevice().GetDevice(); d != nil {
				rec.mu.Lock()
				rec.power[d.GetDeviceId()] = d.GetPower()
				rec.mu.Unlock()
			}
		}
	}()
	return ag, rec, nodeRes.Node.ID
}

func (r *recorder) get(id string) agentv1.PowerState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.power[id]
}

type devView struct {
	ID                string
	Name              string
	Power             string
	State             string
	Priority          *string
	EffectivePriority string `json:"effective_priority"`
	Tags              []string
	Folder            *struct{ ID, Name, Color string }
	Preempted         *struct {
		At     time.Time
		Reason string
	}
	StartPending *struct{ Since, Deadline time.Time } `json:"start_pending"`
	Access       string
	Shared       bool
}

type noCapacity struct {
	Code       string
	Error      string
	Preemption struct {
		Possible   bool
		Candidates []struct {
			ID, Name string
			Priority string
			RAMMB    int64 `json:"ram_mb"`
		}
		FreedRAMMB int64 `json:"freed_ram_mb"`
	}
}

func (n noCapacity) ids() []string {
	var out []string
	for _, c := range n.Preemption.Candidates {
		out = append(out, c.ID)
	}
	return out
}

func eqIDs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func mk(t *testing.T, u *user, name string, ram int, extra map[string]any) devView {
	t.Helper()
	body := map[string]any{"name": name, "template_id": "debian-13", "resources": map[string]any{"vcpus": 1, "ram_mb": ram, "storage_gb": 10}}
	for k, v := range extra {
		body[k] = v
	}
	var d devView
	if code := u.do("POST", "/api/devices", body, &d); code != 201 {
		t.Fatalf("create %s: %d", name, code)
	}
	return d
}

// adminLogin logs the env's own client in as admin and returns a second admin session.
func (e *env) adminLogin() *user {
	e.t.Helper()
	e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil)
	return e.login("admin", "adminpass")
}

func TestFoldersAndTags(t *testing.T) {
	e := setup(t)
	adm := e.adminLogin()
	e.startNode()
	alice := e.newUser("alice", nil, nil)
	bob := e.newUser("bob", nil, nil)
	carol := e.newUser("carol", nil, nil)

	var f struct {
		ID, Name, Color string
		Priority        *string
		Devices         int
	}
	if code := alice.do("POST", "/api/folders", map[string]any{"name": "build & test", "color": "#aabbcc", "priority": "low"}, &f); code != 201 ||
		f.Name != "build & test" || f.Color != "#aabbcc" || f.Priority == nil || *f.Priority != "low" {
		t.Fatalf("create folder: %d %+v", code, f)
	}
	for _, c := range []struct {
		body map[string]any
		want int
	}{
		{map[string]any{"name": "Build & Test"}, 409}, // names are unique per user, case-insensitively
		{map[string]any{"name": ""}, 400},
		{map[string]any{"name": "x", "color": "red"}, 400},
		{map[string]any{"name": "x", "priority": "urgent"}, 400},
		{map[string]any{"name": "prod", "priority": "critical"}, 403}, // only admins
		{map[string]any{"name": "prod", "priority": "high"}, 201},
	} {
		if code := alice.do("POST", "/api/folders", c.body, nil); code != c.want {
			t.Fatalf("create folder %v: %d, want %d", c.body, code, c.want)
		}
	}
	// The same name is fine for another user.
	if code := bob.do("POST", "/api/folders", map[string]any{"name": "build & test"}, nil); code != 201 {
		t.Fatalf("other user's folder: %d", code)
	}
	var mine []struct{ ID, Name string }
	alice.do("GET", "/api/folders", nil, &mine)
	if len(mine) != 2 {
		t.Fatalf("alice's folders: %+v", mine)
	}
	// Other users' folders are invisible and untouchable; admins manage all.
	if code := bob.do("GET", "/api/folders/"+f.ID, nil, nil); code != 404 {
		t.Fatalf("foreign folder get: %d", code)
	}
	if code := bob.do("PATCH", "/api/folders/"+f.ID, map[string]any{"name": "mine now"}, nil); code != 404 {
		t.Fatalf("foreign folder patch: %d", code)
	}
	if code := bob.do("DELETE", "/api/folders/"+f.ID, nil, nil); code != 404 {
		t.Fatalf("foreign folder delete: %d", code)
	}
	var all []struct{ ID, Name string }
	adm.do("GET", "/api/folders?all=true", nil, &all)
	if len(all) != 3 {
		t.Fatalf("admin folders: %+v", all)
	}
	// Only admins may make a folder critical, and users can't touch that again.
	if code := adm.do("PATCH", "/api/folders/"+f.ID, map[string]any{"priority": "critical"}, nil); code != 200 {
		t.Fatalf("admin critical: %d", code)
	}
	if code := alice.do("PATCH", "/api/folders/"+f.ID, map[string]any{"priority": "low"}, nil); code != 403 {
		t.Fatalf("user lowers critical folder: %d", code)
	}
	if code := alice.do("POST", "/api/devices", map[string]any{"name": "sneaky", "template_id": "debian-13", "folder_id": f.ID}, nil); code != 403 {
		t.Fatalf("user files device under critical folder: %d", code)
	}
	if code := adm.do("PATCH", "/api/folders/"+f.ID, map[string]any{"priority": "low", "name": "build"}, &f); code != 200 || f.Name != "build" {
		t.Fatalf("admin resets: %d %+v", code, f)
	}

	// Devices: folder, tags, priority at creation.
	d1 := mk(t, alice, "dev one", 1024, map[string]any{"folder_id": f.ID, "tags": []string{"CI", " nightly ", "ci"}})
	if d1.Folder == nil || d1.Folder.ID != f.ID || len(d1.Tags) != 2 || d1.Tags[0] != "ci" || d1.Tags[1] != "nightly" ||
		d1.Priority != nil || d1.EffectivePriority != "low" {
		t.Fatalf("device with folder: %+v", d1)
	}
	d2 := mk(t, alice, "dev two", 1024, map[string]any{"priority": "high", "tags": []string{"prod"}})
	if d2.Folder != nil || d2.Priority == nil || *d2.Priority != "high" || d2.EffectivePriority != "high" {
		t.Fatalf("device with priority: %+v", d2)
	}
	// Validation.
	for _, c := range []struct {
		body map[string]any
		want int
	}{
		{map[string]any{"tags": []string{"bad/tag"}}, 400},
		{map[string]any{"tags": []string{"ünï"}}, 400},
		{map[string]any{"tags": []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}, 400},
		{map[string]any{"priority": "critical"}, 403},
		{map[string]any{"priority": "meh"}, 400},
		{map[string]any{"folder_id": "nope"}, 400},
		{map[string]any{"folder_id": "00000000-0000-0000-0000-000000000000"}, 400},
	} {
		c.body["name"], c.body["template_id"] = "bad", "debian-13"
		if code := alice.do("POST", "/api/devices", c.body, nil); code != c.want {
			t.Fatalf("create %v: %d, want %d", c.body, code, c.want)
		}
	}
	var many []string
	for i := 0; i < 21; i++ {
		many = append(many, "t"+string(rune('a'+i)))
	}
	if code := alice.do("PATCH", "/api/devices/"+d1.ID, map[string]any{"tags": many}, nil); code != 400 {
		t.Fatalf("too many tags: %d", code)
	}
	// Somebody else's folder can't be used.
	var bf struct{ ID string }
	bob.do("GET", "/api/folders", nil, &[]any{})
	var bobFolders []struct{ ID string }
	bob.do("GET", "/api/folders", nil, &bobFolders)
	bf.ID = bobFolders[0].ID
	if code := alice.do("PATCH", "/api/devices/"+d1.ID, map[string]any{"folder_id": bf.ID}, nil); code != 400 {
		t.Fatalf("foreign folder on device: %d", code)
	}

	// Filter.
	var list []devView
	alice.do("GET", "/api/devices?folder="+f.ID, nil, &list)
	if len(list) != 1 || list[0].ID != d1.ID {
		t.Fatalf("filter by folder id: %+v", list)
	}
	alice.do("GET", "/api/devices?folder=BUILD", nil, &list)
	if len(list) != 1 || list[0].ID != d1.ID {
		t.Fatalf("filter by folder name: %+v", list)
	}
	alice.do("GET", "/api/devices?folder=none", nil, &list)
	if len(list) != 1 || list[0].ID != d2.ID {
		t.Fatalf("filter unfiled: %+v", list)
	}
	alice.do("GET", "/api/devices?tag=ci&tag=nightly", nil, &list)
	if len(list) != 1 || list[0].ID != d1.ID {
		t.Fatalf("filter by tags: %+v", list)
	}
	alice.do("GET", "/api/devices?tag=prod", nil, &list)
	if len(list) != 1 || list[0].ID != d2.ID {
		t.Fatalf("filter by tag: %+v", list)
	}
	alice.do("GET", "/api/devices?tag=ci&tag=prod", nil, &list)
	if len(list) != 0 {
		t.Fatalf("tags must all match: %+v", list)
	}

	// Sharing: tags need manager, folder and priority the owner; the folder
	// shows as a label only.
	p := "/api/devices/" + d1.ID
	alice.do("POST", p+"/shares", map[string]string{"username": "bob", "role": "user"}, nil)
	alice.do("POST", p+"/shares", map[string]string{"username": "carol", "role": "manager"}, nil)
	if code := bob.do("PATCH", p, map[string]any{"tags": []string{"x"}}, nil); code != 403 {
		t.Fatalf("user role sets tags: %d", code)
	}
	var cv devView
	if code := carol.do("PATCH", p, map[string]any{"tags": []string{"from-carol", "ci"}}, &cv); code != 200 || len(cv.Tags) != 2 {
		t.Fatalf("manager sets tags: %d %+v", code, cv)
	}
	for _, body := range []map[string]any{{"folder_id": ""}, {"priority": "high"}} {
		if code := carol.do("PATCH", p, body, nil); code != 403 {
			t.Fatalf("manager changes %v: %d", body, code)
		}
	}
	if cv.Folder == nil || cv.Folder.Name != "build" || cv.Folder.ID != "" || cv.Folder.Color != "" {
		t.Fatalf("share recipients see the folder name only: %+v", cv.Folder)
	}
	var bl []devView
	bob.do("GET", "/api/devices?folder=build", nil, &bl)
	if len(bl) != 1 || bl[0].Folder.ID != "" {
		t.Fatalf("shared device in list: %+v", bl)
	}

	// Priorities: owner sets, critical is admin-only; a critical device is
	// not changed by its owner.
	var pv devView
	if code := alice.do("PATCH", "/api/devices/"+d2.ID, map[string]any{"priority": "low"}, &pv); code != 200 || *pv.Priority != "low" {
		t.Fatalf("lower priority: %d %+v", code, pv)
	}
	if code := alice.do("PATCH", "/api/devices/"+d2.ID, map[string]any{"priority": "critical"}, nil); code != 403 {
		t.Fatalf("user sets critical: %d", code)
	}
	if code := adm.do("PATCH", "/api/devices/"+d2.ID, map[string]any{"priority": "critical"}, &pv); code != 200 || pv.EffectivePriority != "critical" {
		t.Fatalf("admin sets critical: %d %+v", code, pv)
	}
	if code := alice.do("PATCH", "/api/devices/"+d2.ID, map[string]any{"priority": "normal"}, nil); code != 403 {
		t.Fatalf("user changes critical: %d", code)
	}
	if code := adm.do("PATCH", "/api/devices/"+d2.ID, map[string]any{"priority": ""}, &pv); code != 200 || pv.Priority != nil || pv.EffectivePriority != "normal" {
		t.Fatalf("inherit: %d %+v", code, pv)
	}
	// Folder default priority changes the effective one; moving a device between folders too.
	alice.do("PATCH", "/api/folders/"+f.ID, map[string]any{"priority": "high"}, nil)
	alice.do("GET", "/api/devices/"+d1.ID, nil, &pv)
	if pv.EffectivePriority != "high" {
		t.Fatalf("folder default: %+v", pv)
	}

	// Deleting a folder unfiles its devices.
	if code := alice.do("DELETE", "/api/folders/"+f.ID, nil, nil); code != 204 {
		t.Fatalf("delete folder: %d", code)
	}
	alice.do("GET", "/api/devices/"+d1.ID, nil, &pv)
	if pv.Folder != nil || pv.EffectivePriority != "normal" {
		t.Fatalf("after folder delete: %+v", pv)
	}
}

func TestStoppedDevicesDontCountButStartingChecks(t *testing.T) {
	e := setup(t)
	adm := e.adminLogin()
	_, rec, nodeID := e.startRecordedNode()
	_ = adm
	// 16 GB node. Alice may run 10 GB at a time, but own any number of machines up to 3.
	alice := e.newUser("alice", map[string]any{"max_ram_mb": 10240, "max_machines": 3, "max_vcpus": 8}, nil)

	a := mk(t, alice, "a", 8192, nil)
	// Stop it: its RAM is free again for the node and for the user's quota.
	var v devView
	if code := alice.do("PATCH", "/api/devices/"+a.ID, map[string]any{"power": "stopped"}, &v); code != 200 || v.Power != "stopped" {
		t.Fatalf("stop: %d %+v", code, v)
	}
	var me struct {
		Usage struct {
			Machines int
			RAMMB    int64 `json:"ram_mb"`
			VCPUs    int
		}
		Remaining struct {
			RAMMB int64 `json:"ram_mb"`
		}
	}
	alice.do("GET", "/api/auth/me", nil, &me)
	if me.Usage.Machines != 1 || me.Usage.RAMMB != 0 || me.Usage.VCPUs != 0 {
		t.Fatalf("a stopped device only counts as a machine: %+v", me.Usage)
	}
	var node struct {
		Allocated struct {
			RAMMB        int64 `json:"ram_mb"`
			StoppedRAMMB int64 `json:"stopped_ram_mb"`
		}
		RAM struct {
			LimitMB       int64   `json:"limit_mb"`
			AllocatableMB int64   `json:"allocatable_mb"`
			AllocatedMB   int64   `json:"allocated_mb"`
			StoppedMB     int64   `json:"stopped_mb"`
			Overcommit    float64 `json:"overcommit"`
		}
	}
	adm.do("GET", "/api/nodes/"+nodeID, nil, &node)
	if node.Allocated.RAMMB != 0 || node.Allocated.StoppedRAMMB != 8192 || node.RAM.LimitMB != 16384 || node.RAM.AllocatableMB != 16384 ||
		node.RAM.AllocatedMB != 0 || node.RAM.StoppedMB != 8192 || node.RAM.Overcommit != 1 {
		t.Fatalf("node ram: %+v", node)
	}
	// A second 8 GB device runs next to the stopped one (stopped ones don't block it)...
	b := mk(t, alice, "b", 8192, nil)
	// ... and a created-stopped device needs neither node RAM nor quota RAM.
	c := mk(t, alice, "c", 8192, map[string]any{"power": "stopped"})
	// Starting a re-checks the user's running quota (8+8 > 10 GB) before the node's RAM.
	var e422 struct{ Code string }
	if code := alice.do("PATCH", "/api/devices/"+a.ID, map[string]any{"power": "running"}, &e422); code != 422 || e422.Code != "quota_exceeded" {
		t.Fatalf("start over quota: %d %+v", code, e422)
	}
	// The machine quota counts all devices.
	if code := alice.do("POST", "/api/devices", map[string]any{"name": "d", "template_id": "debian-13", "power": "stopped"}, nil); code != 422 {
		t.Fatalf("4th machine: %d", code)
	}
	// Free the quota: stop b, start a and c is then too much for the quota again.
	alice.do("PATCH", "/api/devices/"+b.ID, map[string]any{"power": "stopped"}, nil)
	if code := alice.do("PATCH", "/api/devices/"+a.ID, map[string]any{"power": "running"}, &v); code != 200 || v.Power != "running" {
		t.Fatalf("start a: %d %+v", code, v)
	}
	eventually(t, "agent got power running for a", func() bool { return rec.get(a.ID) == agentv1.PowerState_POWER_STATE_RUNNING })
	// Another user fills the node; starting b then fails with 409 no_capacity (nothing to preempt).
	bobU := e.newUser("bob", nil, nil)
	mk(t, bobU, "bobs", 8192, nil)
	var nc noCapacity
	if code := alice.do("PATCH", "/api/devices/"+c.ID, map[string]any{"power": "running"}, &nc); code != 422 {
		// 8 GB + 8 GB would exceed alice's 10 GB: quota first.
		t.Fatalf("start c over quota: %d %+v", code, nc)
	}
	alice.do("PATCH", "/api/devices/"+a.ID, map[string]any{"power": "stopped"}, nil)
	if code := alice.do("PATCH", "/api/devices/"+b.ID, map[string]any{"power": "running"}, &nc); code != 200 {
		t.Fatalf("start b with room: %d", code)
	}
	if code := alice.do("PATCH", "/api/devices/"+a.ID, map[string]any{"power": "running"}, &nc); code != 422 {
		t.Fatalf("start a over quota again: %d", code)
	}
	// Admin raises alice's quota; the node (16 GB: bob 8 + b 8) is now full.
	var u struct{ ID string }
	adm.do("GET", "/api/auth/me", nil, &u)
	alice.do("GET", "/api/auth/me", nil, &u)
	if code := adm.do("PATCH", "/api/users/"+u.ID, map[string]any{"quota": map[string]any{"max_ram_mb": 100000, "max_machines": 3, "max_vcpus": 8}}, nil); code != 200 {
		t.Fatalf("raise quota: %d", code)
	}
	nc = noCapacity{}
	if code := alice.do("PATCH", "/api/devices/"+a.ID, map[string]any{"power": "running"}, &nc); code != 409 || nc.Code != "no_capacity" ||
		nc.Preemption.Possible || len(nc.Preemption.Candidates) != 0 {
		t.Fatalf("start on a full node: %d %+v", code, nc)
	}
	alice.do("GET", "/api/devices/"+a.ID, nil, &v)
	if v.Power != "stopped" {
		t.Fatalf("a failed start must leave the device stopped: %+v", v)
	}
}

func TestPreemption(t *testing.T) {
	e := setup(t)
	adm := e.adminLogin()
	ag, rec, _ := e.startRecordedNode()
	alice := e.newUser("alice", nil, nil)
	bob := e.newUser("bob", nil, nil)

	// 16 GB node: low 6, normal 6, bob's low 2 GB = 14 GB, 2 GB free.
	low := mk(t, alice, "low", 6144, map[string]any{"priority": "low"})
	normal := mk(t, alice, "normal", 6144, nil)
	bobLow := mk(t, bob, "bob-low", 2048, map[string]any{"priority": "low"})
	for _, d := range []devView{low, normal, bobLow} {
		ag.status(d.ID, agentv1.DeviceState_DEVICE_STATE_RUNNING, true)
	}

	// A high-priority device of 6 GB doesn't fit: stopping alice's low device would (bob's isn't hers).
	var nc noCapacity
	body := map[string]any{"name": "important", "template_id": "debian-13", "priority": "high", "resources": map[string]any{"vcpus": 1, "ram_mb": 6144, "storage_gb": 10}}
	if code := alice.do("POST", "/api/devices", body, &nc); code != 409 || nc.Code != "no_capacity" || !nc.Preemption.Possible ||
		!eqIDs(nc.ids(), []string{low.ID}) || nc.Preemption.FreedRAMMB != 6144 {
		t.Fatalf("create without room: %d %+v", code, nc)
	}
	// Nothing happened yet.
	var v devView
	alice.do("GET", "/api/devices/"+low.ID, nil, &v)
	if v.Power != "running" || v.Preempted != nil {
		t.Fatalf("low must still run: %+v", v)
	}
	// Equal priority is not enough: a normal device can't push out the low one... it can (low < normal),
	// but never the normal one of the same priority.
	nc = noCapacity{}
	body2 := map[string]any{"name": "also normal", "template_id": "debian-13", "resources": map[string]any{"vcpus": 1, "ram_mb": 12000, "storage_gb": 10}}
	if code := alice.do("POST", "/api/devices", body2, &nc); code != 503 {
		t.Fatalf("12 GB needs the normal device to stop too: %d %+v", code, nc)
	}

	// Retry with preempt: the low device is stopped, the new one waits for it.
	body["preempt"] = true
	var imp devView
	if code := alice.do("POST", "/api/devices", body, &imp); code != 201 {
		t.Fatalf("create with preempt: %d", code)
	}
	if imp.Power != "stopped" || imp.StartPending == nil {
		t.Fatalf("new device waits for the victim: %+v", imp)
	}
	alice.do("GET", "/api/devices/"+low.ID, nil, &v)
	if v.Power != "stopped" || v.Preempted == nil || v.Preempted.Reason == "" {
		t.Fatalf("low is stopped by preemption: %+v", v)
	}
	eventually(t, "agent told to stop low", func() bool { return rec.get(low.ID) == agentv1.PowerState_POWER_STATE_STOPPED })
	// The other devices are untouched.
	for _, id := range []string{normal.ID, bobLow.ID} {
		alice.do("GET", "/api/devices/"+id, nil, &v)
		if id == normal.ID && v.Power != "running" {
			t.Fatalf("normal untouched: %+v", v)
		}
	}
	// The new device starts once the node reports the victim as stopped.
	alice.do("GET", "/api/devices/"+imp.ID, nil, &v)
	if v.Power != "stopped" {
		t.Fatalf("not yet: %+v", v)
	}
	ag.status(low.ID, agentv1.DeviceState_DEVICE_STATE_STOPPED, false)
	eventually(t, "important starts", func() bool {
		alice.do("GET", "/api/devices/"+imp.ID, nil, &v)
		return v.Power == "running" && v.StartPending == nil
	})
	eventually(t, "agent told to run important", func() bool { return rec.get(imp.ID) == agentv1.PowerState_POWER_STATE_RUNNING })
	// The preempted device keeps showing why until it is started again.
	alice.do("GET", "/api/devices/"+low.ID, nil, &v)
	if v.Preempted == nil {
		t.Fatalf("preempted marker lost: %+v", v)
	}

	// Starting the stopped low device: the node is full again and low can't preempt anything.
	nc = noCapacity{}
	if code := alice.do("PATCH", "/api/devices/"+low.ID, map[string]any{"power": "running"}, &nc); code != 409 || nc.Preemption.Possible {
		t.Fatalf("low can't start: %d %+v", code, nc)
	}
	// Bob's high device wants to start too, and may only stop his own devices (setting off): not enough.
	bobHigh := mk(t, bob, "bob-high", 8192, map[string]any{"priority": "high", "power": "stopped"})
	nc = noCapacity{}
	if code := bob.do("PATCH", "/api/devices/"+bobHigh.ID, map[string]any{"power": "running"}, &nc); code != 409 || nc.Preemption.Possible || len(nc.Preemption.Candidates) != 0 {
		t.Fatalf("cross-user off: %d %+v", code, nc)
	}
	// Admin turns cross-user preemption on: alice's normal device (6 GB) and bob's own low one (2 GB) are
	// both lower than high. 6 GB more are needed: the normal device alone suffices, so the 2 GB one isn't touched.
	if code := adm.do("PUT", "/api/settings", map[string]any{"cross_user_preemption": true}, nil); code != 200 {
		t.Fatalf("settings: %d", code)
	}
	nc = noCapacity{}
	if code := bob.do("PATCH", "/api/devices/"+bobHigh.ID, map[string]any{"power": "running"}, &nc); code != 409 || !nc.Preemption.Possible ||
		!eqIDs(nc.ids(), []string{normal.ID}) {
		t.Fatalf("cross-user on: %d %+v", code, nc)
	}
	// A critical device is never a candidate, not even for admins.
	adm.do("PATCH", "/api/devices/"+normal.ID, map[string]any{"priority": "critical"}, nil)
	nc = noCapacity{}
	if code := bob.do("PATCH", "/api/devices/"+bobHigh.ID, map[string]any{"power": "running"}, &nc); code != 409 || nc.Preemption.Possible {
		t.Fatalf("critical protected (only 2+... not enough): %d %+v", code, nc)
	}
	// An admin may stop anything below critical, whatever the priorities or owners:
	// 10 GB more are needed, bob's low and alice's high device (8 GB) are the ones that give them.
	adm.do("PUT", "/api/settings", map[string]any{"cross_user_preemption": false}, nil)
	adminDev := mk(t, adm, "adm-dev", 10240, map[string]any{"priority": "low", "power": "stopped"})
	nc = noCapacity{}
	if code := adm.do("PATCH", "/api/devices/"+adminDev.ID, map[string]any{"power": "running"}, &nc); code != 409 || !nc.Preemption.Possible ||
		!eqIDs(nc.ids(), []string{bobLow.ID, imp.ID}) {
		t.Fatalf("admin preempts devices of other users with a higher priority: %d %+v", code, nc)
	}
	// ... but alice, who owns imp, can't use her normal priority to stop it.
	nc = noCapacity{}
	alice.do("PATCH", "/api/devices/"+low.ID, map[string]any{"power": "running"}, &nc)
	if len(nc.Preemption.Candidates) != 0 {
		t.Fatalf("a low device can't preempt anything: %+v", nc)
	}
}

func TestPreemptStartTimesOut(t *testing.T) {
	e := setup(t)
	e.adminLogin()
	ag, _, _ := e.startRecordedNode()
	alice := e.newUser("alice", nil, nil)
	low := mk(t, alice, "low", 12288, map[string]any{"priority": "low"})
	ag.status(low.ID, agentv1.DeviceState_DEVICE_STATE_RUNNING, true)
	hi := mk(t, alice, "hi", 8192, map[string]any{"priority": "high", "power": "stopped"})

	var v devView
	if code := alice.do("PATCH", "/api/devices/"+hi.ID, map[string]any{"power": "running", "preempt": true}, &v); code != 200 || v.StartPending == nil || v.Power != "stopped" {
		t.Fatalf("start with preempt: %d %+v", code, v)
	}
	// Stopping the start cancels it.
	if code := alice.do("PATCH", "/api/devices/"+hi.ID, map[string]any{"power": "stopped"}, &v); code != 200 || v.StartPending != nil {
		t.Fatalf("cancel: %d %+v", code, v)
	}
	// Cancelling doesn't bring the victim back: low stays stopped, so hi simply starts now.
	alice.do("GET", "/api/devices/"+low.ID, nil, &v)
	if v.Power != "stopped" {
		t.Fatalf("victim stays stopped: %+v", v)
	}
	if code := alice.do("PATCH", "/api/devices/"+hi.ID, map[string]any{"power": "running"}, &v); code != 200 || v.Power != "running" || v.StartPending != nil {
		t.Fatalf("hi starts, room is free: %d %+v", code, v)
	}
	// A start that waits too long is dropped: age it in the database.
	alice.do("PATCH", "/api/devices/"+hi.ID, map[string]any{"power": "stopped"}, nil)
	alice.do("PATCH", "/api/devices/"+low.ID, map[string]any{"power": "running"}, nil)
	ag.status(low.ID, agentv1.DeviceState_DEVICE_STATE_RUNNING, true)
	if code := alice.do("PATCH", "/api/devices/"+hi.ID, map[string]any{"power": "running", "preempt": true}, &v); code != 200 || v.StartPending == nil {
		t.Fatalf("start with preempt: %d %+v", code, v)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, e.dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `UPDATE devices SET start_pending_since = now() - interval '10 minutes' WHERE id=$1`, hi.ID); err != nil {
		t.Fatal(err)
	}
	e.svc.ProcessPendingStarts(ctx)
	alice.do("GET", "/api/devices/"+hi.ID, nil, &v)
	if v.StartPending != nil || v.Power != "stopped" {
		t.Fatalf("timed out start: %+v", v)
	}
}

func TestMemorySheddingLoop(t *testing.T) {
	e := setup(t)
	adm := e.adminLogin()
	ag, rec, nodeID := e.startRecordedNode()
	alice := e.newUser("alice", nil, nil)
	crit := mk(t, alice, "crit", 1024, nil)
	adm.do("PATCH", "/api/devices/"+crit.ID, map[string]any{"priority": "critical"}, nil)
	high := mk(t, alice, "high", 1024, map[string]any{"priority": "high"})
	low := mk(t, alice, "low", 1024, map[string]any{"priority": "low"})
	norm := mk(t, alice, "norm", 1024, nil)
	for _, d := range []devView{crit, high, low, norm} {
		ag.status(d.ID, agentv1.DeviceState_DEVICE_STATE_RUNNING, true)
	}
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	e.svc.SetShedTiming(60*time.Second, 2*time.Minute, func() time.Time { return now })
	ctx := context.Background()
	beat := func(usedMB int64) {
		e.svc.NodeHeartbeat(ctx, nodeID, &agentv1.Heartbeat{Usage: &agentv1.ResourceUsage{HostRamUsedMb: usedMB}})
	}
	state := func(id string) devView {
		var v devView
		alice.do("GET", "/api/devices/"+id, nil, &v)
		return v
	}
	// Host has 32768 MB: 95% = 31130 MB. Off by default: nothing happens.
	beat(32000)
	now = now.Add(2 * time.Minute)
	beat(32000)
	if state(low.ID).Power != "running" {
		t.Fatal("shedding is off by default")
	}
	if code := adm.do("PUT", "/api/settings", map[string]any{"memory_shedding": true}, nil); code != 200 {
		t.Fatalf("settings: %d", code)
	}
	// Above the threshold, but not long enough.
	beat(32000)
	now = now.Add(30 * time.Second)
	beat(32000)
	if state(low.ID).Power != "running" {
		t.Fatal("must wait for 60 s")
	}
	// A dip below the threshold restarts the clock.
	beat(20000)
	now = now.Add(40 * time.Second)
	beat(32000)
	now = now.Add(40 * time.Second)
	beat(32000)
	if state(low.ID).Power != "running" {
		t.Fatal("the clock restarts after a dip")
	}
	// 60 s above: the lowest-priority device goes first.
	now = now.Add(30 * time.Second)
	beat(32000)
	v := state(low.ID)
	if v.Power != "stopped" || v.Preempted == nil || v.Preempted.Reason == "" {
		t.Fatalf("low must be shed: %+v", v)
	}
	eventually(t, "agent told to stop", func() bool { return rec.get(low.ID) == agentv1.PowerState_POWER_STATE_STOPPED })
	// Cool-down: still high, but one device at a time.
	now = now.Add(30 * time.Second)
	beat(32000)
	if state(norm.ID).Power != "running" {
		t.Fatal("cool-down")
	}
	now = now.Add(2 * time.Minute)
	beat(32000)
	if state(norm.ID).Power != "stopped" || state(high.ID).Power != "running" {
		t.Fatal("normal is next")
	}
	now = now.Add(3 * time.Minute)
	beat(32000)
	if state(high.ID).Power != "stopped" {
		t.Fatal("then high")
	}
	// Critical devices are never shed.
	now = now.Add(3 * time.Minute)
	beat(32000)
	now = now.Add(3 * time.Minute)
	beat(32000)
	if state(crit.ID).Power != "running" {
		t.Fatal("critical device was shed")
	}
}

func TestNodeRAMOvercommit(t *testing.T) {
	e := setup(t)
	adm := e.adminLogin()
	_, _, nodeID := e.startRecordedNode()
	alice := e.newUser("alice", nil, nil)
	mk(t, alice, "first", 12288, nil)
	// 16 GB node: another 12 GB doesn't fit...
	body := map[string]any{"name": "second", "template_id": "debian-13", "resources": map[string]any{"ram_mb": 12288}}
	if code := alice.do("POST", "/api/devices", body, nil); code != 503 && code != 409 {
		t.Fatalf("no room: %d", code)
	}
	for _, bad := range []any{0.5, 9, "x"} {
		if code := adm.do("PATCH", "/api/nodes/"+nodeID, map[string]any{"ram_overcommit": bad}, nil); code != 400 {
			t.Fatalf("invalid ratio %v: %d", bad, code)
		}
	}
	var n struct {
		RAMOvercommit *float64 `json:"ram_overcommit"`
		RAM           struct {
			AllocatableMB int64   `json:"allocatable_mb"`
			AllocatedMB   int64   `json:"allocated_mb"`
			Overcommit    float64 `json:"overcommit"`
		}
	}
	// ... but with a ratio of 1.5 (24 GB) it does.
	if code := adm.do("PATCH", "/api/nodes/"+nodeID, map[string]any{"ram_overcommit": 1.5}, &n); code != 200 || n.RAMOvercommit == nil || *n.RAMOvercommit != 1.5 ||
		n.RAM.AllocatableMB != 24576 || n.RAM.Overcommit != 1.5 {
		t.Fatalf("set ratio: %d %+v", code, n)
	}
	if code := alice.do("POST", "/api/devices", body, nil); code != 201 {
		t.Fatalf("with overcommit: %d", code)
	}
	adm.do("GET", "/api/nodes/"+nodeID, nil, &n)
	if n.RAM.AllocatedMB != 24576 {
		t.Fatalf("allocated: %+v", n)
	}
	// null goes back to the global setting; the node's own 1 beats a global ratio.
	if code := adm.do("PATCH", "/api/nodes/"+nodeID, map[string]any{"ram_overcommit": nil}, &n); code != 200 || n.RAMOvercommit != nil || n.RAM.Overcommit != 1 {
		t.Fatalf("clear ratio: %d %+v", code, n)
	}
	adm.do("PUT", "/api/settings", map[string]any{"overcommit_ram": true, "ram_overcommit_ratio": 2.0}, nil)
	adm.do("GET", "/api/nodes/"+nodeID, nil, &n)
	if n.RAM.Overcommit != 2 || n.RAM.AllocatableMB != 32768 {
		t.Fatalf("global ratio: %+v", n)
	}
	adm.do("PATCH", "/api/nodes/"+nodeID, map[string]any{"ram_overcommit": 1}, &n)
	if n.RAM.Overcommit != 1 || n.RAM.AllocatableMB != 16384 {
		t.Fatalf("node ratio 1 wins: %+v", n)
	}
}

func TestPreemptionNotifications(t *testing.T) {
	e := setup(t, func(c *config.Config, d *core.Deps) { d.NotifyRetryDelays = []time.Duration{} })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	e.svc.Notifier().Start(ctx)
	adm := e.adminLogin()
	ag, _, _ := e.startRecordedNode()
	alice := e.newUser("alice", nil, nil)
	bob := e.newUser("bob", nil, nil)
	sinks := map[string]*hookSink{"alice": {}, "bob": {}, "admin": {}}
	for name, u := range map[string]*user{"alice": alice, "bob": bob, "admin": adm} {
		hook := httptestServer(t, sinks[name])
		if code := u.do("POST", "/api/me/notification-channels", map[string]any{"name": "hook", "type": "webhook",
			"config": map[string]string{"url": hook}, "events": []string{"device.preempted", "device.start_failed"}}, nil); code != 201 {
			t.Fatalf("channel of %s: %d", name, code)
		}
	}
	low := mk(t, alice, "low", 12288, map[string]any{"priority": "low"})
	alice.do("POST", "/api/devices/"+low.ID+"/shares", map[string]string{"username": "bob", "role": "viewer"}, nil)
	ag.status(low.ID, agentv1.DeviceState_DEVICE_STATE_RUNNING, true)
	hi := mk(t, alice, "hi", 8192, map[string]any{"priority": "high", "power": "stopped"})
	var v devView
	if code := alice.do("PATCH", "/api/devices/"+hi.ID, map[string]any{"power": "running", "preempt": true}, &v); code != 200 {
		t.Fatalf("preempt: %d", code)
	}
	// The owner, the share recipient and the admin are told.
	for name, s := range sinks {
		eventually(t, name+" gets device.preempted", func() bool { return s.count("device.preempted") == 1 })
		if ev := s.last("device.preempted"); ev.Device.ID != low.ID {
			t.Fatalf("%s: %+v", name, ev)
		}
	}
	// A start that times out is reported to the owner.
	conn, err := pgx.Connect(context.Background(), e.dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	conn.Exec(context.Background(), `UPDATE devices SET start_pending_since = now() - interval '10 minutes' WHERE id=$1`, hi.ID)
	e.svc.ProcessPendingStarts(context.Background())
	eventually(t, "start_failed", func() bool { return sinks["alice"].count("device.start_failed") == 1 })
	if sinks["bob"].count("device.start_failed") != 0 {
		t.Fatal("bob has no access to hi")
	}
}
