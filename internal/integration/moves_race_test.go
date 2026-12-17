package integration

import (
	"context"
	"errors"
	"testing"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"github.com/google/uuid"

	"github.com/finn-freitag/tossbox/internal/store"
)

// A rollback decided from a stale view of a move (it was queued, but has
// started since) must not touch anything: the device stays stopped for the
// export, the move backup and artifact stay, the move stays exporting.
func TestMoveStateTransitionsAreConditional(t *testing.T) {
	e := setup(t)
	if code := e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil); code != 200 {
		t.Fatal("login")
	}
	agA, nodeA := v09Agent(t, e, "node-a", "10.0.0.1")
	_, nodeB := v09Agent(t, e, "node-b", "10.0.0.2")
	var dev struct{ ID string }
	if c := e.do("POST", "/api/devices", map[string]any{"name": "src", "template_id": "debian-13", "node_id": nodeA,
		"resources": map[string]any{"vcpus": 2, "ram_mb": 2048, "storage_gb": 20}}, &dev); c != 201 {
		t.Fatalf("create: %d", c)
	}
	agA.waitApply("create", func(s *agentv1.DeviceSpec) bool { return s.GetDeviceId() == dev.ID })
	ctx := context.Background()
	d, err := e.store.GetDevice(ctx, dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := &store.Move{ID: uuid.NewString(), DeviceID: dev.ID, SourceNodeID: nodeA, TargetNodeID: nodeB, Drain: true, PrevPower: d.Power}
	if err := e.store.InsertMove(ctx, m); err != nil {
		t.Fatal(err)
	}
	stale, _ := e.store.GetMove(ctx, m.ID) // queued: what UndrainNode used to hold on to

	bid := uuid.NewString()
	art := moveArt(d, nodeA)
	if err := e.store.StartMoveExport(ctx, stale, bid, art); err != nil {
		t.Fatalf("start export: %v", err)
	}
	// Starting twice (or after a rollback) is refused and changes nothing.
	if err := e.store.StartMoveExport(ctx, stale, uuid.NewString(), moveArt(d, nodeA)); !errors.Is(err, store.ErrMoveChanged) {
		t.Fatalf("second start: %v", err)
	}
	if err := e.store.RollbackMove(ctx, stale, store.MoveCancelled, "stale"); !errors.Is(err, store.ErrMoveChanged) {
		t.Fatalf("stale rollback: %v", err)
	}
	cur, _ := e.store.GetMove(ctx, m.ID)
	d2, _ := e.store.GetDevice(ctx, dev.ID)
	if cur.State != store.MoveExporting || cur.BackupID != bid || d2.Power != "stopped" || d2.Backup(bid) == nil {
		t.Fatalf("state changed by stale rollback: move=%+v power=%s", cur, d2.Power)
	}
	// Cutover only from restoring.
	if err := e.store.CutoverMove(ctx, cur); !errors.Is(err, store.ErrMoveChanged) {
		t.Fatalf("cutover from exporting: %v", err)
	}
	// A rollback with the current state works and restores the power state.
	if err := e.store.RollbackMove(ctx, cur, store.MoveCancelled, "now"); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if d3, _ := e.store.GetDevice(ctx, dev.ID); d3.Power != d.Power || d3.Backup(bid) != nil {
		t.Fatalf("after rollback: power=%s", d3.Power)
	}
}

// Undraining must not roll back a move that has already started.
func TestUndrainKeepsStartedMoves(t *testing.T) {
	e := setup(t)
	if code := e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil); code != 200 {
		t.Fatal("login")
	}
	agA, nodeA := v09Agent(t, e, "node-a", "10.0.0.1")
	_, nodeB := v09Agent(t, e, "node-b", "10.0.0.2")
	var dev struct{ ID string }
	e.do("POST", "/api/devices", map[string]any{"name": "src", "template_id": "debian-13", "node_id": nodeA,
		"resources": map[string]any{"vcpus": 2, "ram_mb": 2048, "storage_gb": 20}}, &dev)
	agA.waitApply("create", func(s *agentv1.DeviceSpec) bool { return s.GetDeviceId() == dev.ID })
	ctx := context.Background()
	d, _ := e.store.GetDevice(ctx, dev.ID)
	m := &store.Move{ID: uuid.NewString(), DeviceID: dev.ID, SourceNodeID: nodeA, TargetNodeID: nodeB, Drain: true, PrevPower: d.Power}
	if err := e.store.InsertMove(ctx, m); err != nil {
		t.Fatal(err)
	}
	art := moveArt(d, nodeA)
	if err := e.store.StartMoveExport(ctx, m, uuid.NewString(), art); err != nil {
		t.Fatal(err)
	}
	if c := e.do("POST", "/api/nodes/"+nodeA+"/undrain", nil, nil); c != 200 && c != 202 {
		t.Fatalf("undrain: %d", c)
	}
	if cur, _ := e.store.GetMove(ctx, m.ID); cur.State != store.MoveExporting {
		t.Fatalf("started move was rolled back: %s", cur.State)
	}
	if d2, _ := e.store.GetDevice(ctx, dev.ID); d2.Power != "stopped" {
		t.Fatalf("power %s", d2.Power)
	}
}

func moveArt(d *store.Device, node string) *store.Artifact {
	return &store.Artifact{ID: uuid.NewString(), Kind: store.ArtifactKindBackup, Purpose: store.ArtifactPurposeMove, OwnerID: d.OwnerID,
		Driver: d.Driver, SourceDeviceID: d.ID, SourceNodeID: node, Name: "move", Source: []byte("{}")}
}

// New installs refuse notification channels that target loopback.
func TestNotifyPrivateTargetsBlockedByDefault(t *testing.T) {
	e := setup(t)
	if code := e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil); code != 200 {
		t.Fatal("login")
	}
	// setup relaxes the setting for the local webhook sinks; a fresh
	// install has the default, which blocks.
	if c := e.do("PUT", "/api/settings", map[string]any{"notify_block_private_targets": true}, nil); c != 200 {
		t.Fatalf("settings: %d", c)
	}
	if c := e.do("POST", "/api/me/notification-channels", map[string]any{"name": "hook", "type": "webhook",
		"config": map[string]string{"url": "http://127.0.0.1:9/x"}}, nil); c != 400 {
		t.Fatalf("loopback webhook: %d", c)
	}
}

// The target node of a running move can't be deleted.
func TestDeleteNodeRefusedWhileMoveTargetsIt(t *testing.T) {
	e := setup(t)
	if code := e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil); code != 200 {
		t.Fatal("login")
	}
	agA, nodeA := v09Agent(t, e, "node-a", "10.0.0.1")
	_, nodeB := v09Agent(t, e, "node-b", "10.0.0.2")
	var dev struct{ ID string }
	e.do("POST", "/api/devices", map[string]any{"name": "src", "template_id": "debian-13", "node_id": nodeA,
		"resources": map[string]any{"vcpus": 2, "ram_mb": 2048, "storage_gb": 20}}, &dev)
	agA.waitApply("create", func(s *agentv1.DeviceSpec) bool { return s.GetDeviceId() == dev.ID })
	ctx := context.Background()
	d, _ := e.store.GetDevice(ctx, dev.ID)
	m := &store.Move{ID: uuid.NewString(), DeviceID: dev.ID, SourceNodeID: nodeA, TargetNodeID: nodeB, PrevPower: d.Power}
	if err := e.store.InsertMove(ctx, m); err != nil {
		t.Fatal(err)
	}
	if c := e.do("DELETE", "/api/nodes/"+nodeB, nil, nil); c != 409 {
		t.Fatalf("delete move target: %d", c)
	}
	if err := e.store.SetMoveState(ctx, m.ID, store.MoveCancelled, "", ""); err != nil {
		t.Fatal(err)
	}
	if c := e.do("DELETE", "/api/nodes/"+nodeB, nil, nil); c != 204 {
		t.Fatalf("delete idle node: %d", c)
	}
}
