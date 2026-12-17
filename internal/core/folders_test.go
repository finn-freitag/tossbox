package core

import (
	"strings"
	"testing"
	"time"

	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/store"
)

func TestNormalizeTags(t *testing.T) {
	got, err := NormalizeTags([]string{" CI ", "ci", "nightly build", "a.b_c-d", ""})
	if err != nil || strings.Join(got, "|") != "ci|nightly build|a.b_c-d" {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"a/b", "ünï", "-lead", strings.Repeat("x", MaxTagLength+1), "a;b", "tab\tx"} {
		if _, err := NormalizeTags([]string{bad}); err == nil {
			t.Errorf("tag %q accepted", bad)
		}
	}
	var many []string
	for i := 0; i <= MaxTagsPerDevice; i++ {
		many = append(many, "t"+strings.Repeat("a", i))
	}
	if _, err := NormalizeTags(many); err == nil {
		t.Error("too many tags accepted")
	}
}

func TestParseSettablePriority(t *testing.T) {
	user := Principal{User: &store.User{Role: model.RoleUser}}
	admin := Principal{User: &store.User{Role: model.RoleAdmin}}
	if p, err := parseSettablePriority(user, ""); p != nil || err != nil {
		t.Fatalf("empty = inherit: %v %v", p, err)
	}
	if p, err := parseSettablePriority(user, "High"); err != nil || *p != model.PriorityHigh {
		t.Fatalf("high: %v %v", p, err)
	}
	if _, err := parseSettablePriority(user, "critical"); model.AsError(err).Code != model.CodeForbidden {
		t.Fatalf("critical for users: %v", err)
	}
	if p, err := parseSettablePriority(admin, "critical"); err != nil || *p != model.PriorityCritical {
		t.Fatalf("critical for admins: %v %v", p, err)
	}
	if _, err := parseSettablePriority(admin, "x"); model.AsError(err).Code != model.CodeValidation {
		t.Fatalf("unknown: %v", err)
	}
}

func TestDeviceLoadAndUsage(t *testing.T) {
	hi, low := model.PriorityHigh, model.PriorityLow
	now := time.Now()
	running := &store.Device{ID: "r", Power: model.PowerRunning, Res: model.Resources{VCPUs: 2, RAMMB: 1024, StorageGB: 10}, Priority: &hi}
	stopped := &store.Device{ID: "s", Power: model.PowerStopped, Res: model.Resources{VCPUs: 2, RAMMB: 2048, StorageGB: 20}, FolderPriority: &low}
	pending := &store.Device{ID: "p", Power: model.PowerStopped, StartPendingSince: &now, Res: model.Resources{VCPUs: 1, RAMMB: 512, StorageGB: 5}}
	restarting := &store.Device{ID: "x", Power: model.PowerStopped, RestartPending: true, Res: model.Resources{VCPUs: 1, RAMMB: 256, StorageGB: 5}}
	if deviceLoad(running, nil).Stopped || !deviceLoad(stopped, nil).Stopped || deviceLoad(pending, nil).Stopped || deviceLoad(restarting, nil).Stopped {
		t.Fatal("running, pending and restarting devices reserve, stopped ones don't")
	}
	if l := deviceLoad(running, nil); l.Priority != model.PriorityHigh || l.Locked {
		t.Fatalf("load: %+v", l)
	}
	if l := deviceLoad(stopped, nil); l.Priority != model.PriorityLow {
		t.Fatalf("folder priority: %+v", l)
	}
	// A device in a move can't be preempted and counts by its power state before the move.
	moved := &store.Device{ID: "m", Power: model.PowerStopped, Res: model.Resources{RAMMB: 100}}
	if l := deviceLoad(moved, &store.Move{PrevPower: model.PowerRunning}); l.Stopped || !l.Locked {
		t.Fatalf("moving running device: %+v", l)
	}
	if l := deviceLoad(moved, &store.Move{PrevPower: model.PowerStopped}); !l.Stopped || !l.Locked {
		t.Fatalf("moving stopped device: %+v", l)
	}
	u := usageOf([]*store.Device{running, stopped, pending, restarting})
	if u.Machines != 4 || u.VCPUs != 4 || u.RAMMB != 1024+512+256 || u.StorageGB != 40 {
		t.Fatalf("usage: %+v", u)
	}
}
