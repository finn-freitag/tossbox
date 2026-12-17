package scheduler

import (
	"testing"
	"time"

	"github.com/finn-freitag/tossbox/internal/model"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func load(id, owner string, prio model.Priority, ram int64, started time.Duration) DeviceLoad {
	return DeviceLoad{ID: id, Name: id, OwnerID: owner, Driver: "libvirt", Priority: prio,
		Res: model.Resources{VCPUs: 1, RAMMB: ram}, PowerChangedAt: t0.Add(started)}
}

func fullNode(devs ...DeviceLoad) Node {
	n := homelab()
	n.Limits.RAMMB = 16384
	n.Devices = devs
	return n
}

func ids(l []DeviceLoad) []string {
	var out []string
	for _, v := range l {
		out = append(out, v.ID)
	}
	return out
}

func eq(a, b []string) bool {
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

func TestPreemptorMay(t *testing.T) {
	own := load("a", "u1", model.PriorityLow, 1, 0)
	other := load("b", "u2", model.PriorityLow, 1, 0)
	high := load("c", "u1", model.PriorityHigh, 1, 0)
	crit := load("d", "u1", model.PriorityCritical, 1, 0)
	stopped := own
	stopped.Stopped = true
	locked := own
	locked.Locked = true
	user := Preemptor{UserID: "u1", Priority: model.PriorityNormal}
	cases := []struct {
		name string
		p    Preemptor
		v    DeviceLoad
		want bool
	}{
		{"own lower", user, own, true},
		{"own equal", Preemptor{UserID: "u1", Priority: model.PriorityLow}, own, false},
		{"own higher", user, high, false},
		{"other user, setting off", user, other, false},
		{"other user, setting on", Preemptor{UserID: "u1", Priority: model.PriorityNormal, CrossUser: true}, other, true},
		{"other user higher, setting on", Preemptor{UserID: "u1", Priority: model.PriorityLow, CrossUser: true}, other, false},
		{"admin any user", Preemptor{UserID: "adm", Admin: true, Priority: model.PriorityLow}, high, true},
		{"admin never critical", Preemptor{UserID: "adm", Admin: true, Priority: model.PriorityCritical}, crit, false},
		{"critical protected", Preemptor{UserID: "u1", Priority: model.PriorityCritical, CrossUser: true}, crit, false},
		{"stopped", user, stopped, false},
		{"locked", user, locked, false},
	}
	for _, c := range cases {
		if got := c.p.May(c.v); got != c.want {
			t.Errorf("%s: May = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPlanPreemptionOrderAndMinimal(t *testing.T) {
	s := model.DefaultSettings()
	// 16 GB node: 4 x 4 GB running. A high device needs 6 GB.
	n := fullNode(
		load("old-low", "u1", model.PriorityLow, 4096, 0),
		load("new-low", "u1", model.PriorityLow, 4096, time.Hour),
		load("normal", "u1", model.PriorityNormal, 4096, 2*time.Hour),
		load("other-high", "u2", model.PriorityHigh, 4096, 3*time.Hour),
	)
	check := func(m Node) string { return FitRunning(&m, model.Resources{VCPUs: 1, RAMMB: 6144}, s) }
	p := Preemptor{UserID: "u1", Priority: model.PriorityHigh}
	v, need, ok := PlanPreemption(n, p, check)
	if !need || !ok {
		t.Fatalf("need=%v ok=%v", need, ok)
	}
	// Lowest priority first, the most recently started of them before the older one; two are needed (2 x 4 GB >= 6 GB).
	if got := ids(v); !eq(got, []string{"new-low", "old-low"}) {
		t.Fatalf("victims %v", got)
	}
	// A 3 GB request needs only one victim: the most recently started low one.
	check = func(m Node) string { return FitRunning(&m, model.Resources{VCPUs: 1, RAMMB: 3000}, s) }
	v, _, ok = PlanPreemption(n, p, check)
	if !ok || !eq(ids(v), []string{"new-low"}) {
		t.Fatalf("victims %v ok=%v", ids(v), ok)
	}
	// Normal priority caller: only the two low devices are candidates, 12 GB can't be freed from them.
	check = func(m Node) string { return FitRunning(&m, model.Resources{VCPUs: 1, RAMMB: 12000}, s) }
	if _, need, ok := PlanPreemption(n, Preemptor{UserID: "u1", Priority: model.PriorityNormal}, check); !need || ok {
		t.Fatalf("12 GB must not be possible: need=%v ok=%v", need, ok)
	}
	// Enough room: nothing to stop.
	check = func(m Node) string { return "" }
	if v, need, ok := PlanPreemption(n, p, check); need || !ok || len(v) != 0 {
		t.Fatalf("fits already: %v %v %v", v, need, ok)
	}
}

func TestPlanPreemptionPrunesUnneeded(t *testing.T) {
	s := model.DefaultSettings()
	// Greedy by priority would take small-low, then big-normal; the small one isn't needed in the end.
	n := fullNode(
		load("small-low", "u1", model.PriorityLow, 1024, 0),
		load("big-normal", "u1", model.PriorityNormal, 15360, 0),
	)
	check := func(m Node) string { return FitRunning(&m, model.Resources{VCPUs: 1, RAMMB: 14000}, s) }
	v, _, ok := PlanPreemption(n, Preemptor{UserID: "u1", Priority: model.PriorityHigh}, check)
	if !ok || !eq(ids(v), []string{"big-normal"}) {
		t.Fatalf("victims %v ok=%v", ids(v), ok)
	}
}

func TestPickWithPreemption(t *testing.T) {
	s := model.DefaultSettings()
	a := fullNode(load("a1", "u1", model.PriorityNormal, 16000, 0))
	a.ID, a.Name = "a", "a"
	b := fullNode(load("b1", "u1", model.PriorityLow, 8000, 0), load("b2", "u1", model.PriorityLow, 8000, time.Hour))
	b.ID, b.Name = "b", "b"
	r := req(10000, 10, 10)
	r.Family = "linux"
	p := Preemptor{UserID: "u1", Priority: model.PriorityHigh}
	pl, victims, err := PickWithPreemption([]Node{a, b}, r, s, p)
	if err != nil || pl.NodeID != "b" || len(victims) != 2 {
		t.Fatalf("want node b with two victims, got %v %v %v", pl, ids(victims), err)
	}
	// The same request from a caller that may only stop devices below low: no placement, original error.
	if _, _, err := PickWithPreemption([]Node{a, b}, r, s, Preemptor{UserID: "u1", Priority: model.PriorityLow}); err == nil {
		t.Fatal("equal priority must not preempt")
	}
	// Fits without preemption: no victims.
	small := req(100, 10, 10)
	small.Family = "linux"
	if _, victims, err := PickWithPreemption([]Node{b}, small, s, p); err != nil || len(victims) != 0 {
		t.Fatalf("no victims needed: %v %v", victims, err)
	}
}

func TestShedVictim(t *testing.T) {
	n := fullNode(
		load("crit", "u1", model.PriorityCritical, 1, 0),
		load("high", "u1", model.PriorityHigh, 1, 0),
		load("low", "u1", model.PriorityLow, 1, 0),
	)
	if v, ok := ShedVictim(n); !ok || v.ID != "low" {
		t.Fatalf("victim %v %v", v.ID, ok)
	}
	n.Devices[2].Stopped = true
	if v, _ := ShedVictim(n); v.ID != "high" {
		t.Fatalf("victim %v", v.ID)
	}
	n.Devices[1].Locked = true
	if _, ok := ShedVictim(n); ok {
		t.Fatal("critical devices are never shed")
	}
}

func TestStoppedRequestAndStartQuota(t *testing.T) {
	s := model.DefaultSettings()
	n := fullNode(load("big", "u1", model.PriorityNormal, 16384, 0))
	r := req(8192, 10, 10)
	r.Family = "linux"
	if _, err := Pick([]Node{n}, r, s); err == nil {
		t.Fatal("running request must not fit")
	}
	r.Stopped = true
	if _, err := Pick([]Node{n}, r, s); err != nil {
		t.Fatalf("a stopped device needs no RAM: %v", err)
	}
	q := model.Quota{MaxMachines: 2, MaxRAMMB: 4096, MaxVCPUs: 4, MaxStorageGB: 10}
	u := model.Usage{Machines: 2, RAMMB: 3072, VCPUs: 2, StorageGB: 10}
	res := model.Resources{VCPUs: 1, RAMMB: 1024, StorageGB: 10}
	if err := CheckQuota(q, u, QuotaRequest{Start: true, Res: res}); err != nil {
		t.Fatalf("starting only checks vCPUs and RAM: %v", err)
	}
	res.RAMMB = 2048
	if err := CheckQuota(q, u, QuotaRequest{Start: true, Res: res}); err == nil {
		t.Fatal("RAM quota must apply to starting")
	}
	if err := CheckQuota(q, u, QuotaRequest{Stopped: true, Res: model.Resources{VCPUs: 1, RAMMB: 9999, StorageGB: 1}}); err == nil {
		t.Fatal("machine quota applies to stopped devices")
	}
	u.Machines = 1
	if err := CheckQuota(q, u, QuotaRequest{Stopped: true, Res: model.Resources{VCPUs: 1, RAMMB: 9999}, TTLHours: 1}); err != nil {
		t.Fatalf("a stopped device adds no RAM or vCPUs to the quota: %v", err)
	}
}
