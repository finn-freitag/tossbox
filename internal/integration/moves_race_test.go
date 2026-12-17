package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"github.com/google/uuid"

	"github.com/finn-freitag/tossbox/internal/api"
	"google.golang.org/grpc/codes"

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

// Parallel uploads of one owner can't each take the whole remaining
// off-node quota: the second one's declared size is checked against the
// first one's reservation.
func TestParallelUploadsShareTheQuota(t *testing.T) {
	e := setup(t)
	if code := e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil); code != 200 {
		t.Fatal("login")
	}
	ag, node := v09Agent(t, e, "node-a", "10.0.0.1")
	u := e.newUser("quotauser", map[string]any{"max_artifact_storage_gb": 1}, nil)
	var dev struct{ ID string }
	if c := u.do("POST", "/api/devices", map[string]any{"name": "q", "template_id": "debian-13", "node_id": node,
		"resources": map[string]any{"vcpus": 1, "ram_mb": 1024, "storage_gb": 10}}, &dev); c != 201 {
		t.Fatalf("create: %d", c)
	}
	ag.waitApply("create", func(s *agentv1.DeviceSpec) bool { return s.GetDeviceId() == dev.ID })
	ag.send(&agentv1.DeviceStatus{DeviceId: dev.ID, State: agentv1.DeviceState_DEVICE_STATE_RUNNING, Ready: true})
	for _, n := range []string{"b1", "b2"} {
		if c := u.do("POST", "/api/devices/"+dev.ID+"/backups", map[string]any{"name": n, "export": true}, nil); c != 202 {
			t.Fatalf("backup %s: %d", n, c)
		}
	}
	sp := ag.waitApply("two exports", func(s *agentv1.DeviceSpec) bool {
		return s.GetDeviceId() == dev.ID && len(s.GetBackups()) == 2 && s.GetBackups()[1].GetExport() != nil
	})
	info := &agentv1.ArtifactInfo{Kind: agentv1.ArtifactKind_ARTIFACT_KIND_BACKUP, Driver: "libvirt", Arch: "x86_64", Format: "tar", Compression: "zstd"}
	open := func(i int) agentv1.Artifacts_UploadClient {
		tgt := sp.GetBackups()[i].GetExport()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		t.Cleanup(cancel)
		st, err := agentv1.NewArtifactsClient(ag.conn).Upload(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Send(&agentv1.UploadRequest{Msg: &agentv1.UploadRequest_Header{Header: &agentv1.UploadHeader{
			ArtifactId: tgt.GetArtifactId(), Token: tgt.GetUploadToken(), Info: info, SizeBytes: 700 << 20}}}); err != nil {
			t.Fatal(err)
		}
		return st
	}
	first := open(0)
	// The first upload's header must have been processed.
	time.Sleep(500 * time.Millisecond)
	second := open(1)
	if _, err := second.CloseAndRecv(); code(err) != codes.ResourceExhausted {
		t.Fatalf("second parallel upload: %v", err)
	}
	_ = first
}

// A device whose backup is still being copied off the node can't be moved.
func TestMoveRefusedWhileExportRuns(t *testing.T) {
	e := setup(t)
	if code := e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil); code != 200 {
		t.Fatal("login")
	}
	ag, nodeA := v09Agent(t, e, "node-a", "10.0.0.1")
	v09Agent(t, e, "node-b", "10.0.0.2")
	var dev struct{ ID string }
	e.do("POST", "/api/devices", map[string]any{"name": "src", "template_id": "debian-13", "node_id": nodeA,
		"resources": map[string]any{"vcpus": 2, "ram_mb": 2048, "storage_gb": 20}}, &dev)
	ag.waitApply("create", func(s *agentv1.DeviceSpec) bool { return s.GetDeviceId() == dev.ID })
	ag.send(&agentv1.DeviceStatus{DeviceId: dev.ID, State: agentv1.DeviceState_DEVICE_STATE_RUNNING, Ready: true})
	if c := e.do("POST", "/api/devices/"+dev.ID+"/backups", map[string]any{"name": "b", "export": true}, nil); c != 202 {
		t.Fatalf("backup: %d", c)
	}
	if c := e.do("POST", "/api/devices/"+dev.ID+"/move", map[string]any{}, nil); c != 409 {
		t.Fatalf("move during export: %d", c)
	}
}

// An event stream ends when its session is revoked or its user demoted.
func TestSSEEndsWhenSessionOrRoleChanges(t *testing.T) {
	old := api.SSEKeepalive
	api.SSEKeepalive = 100 * time.Millisecond
	t.Cleanup(func() { api.SSEKeepalive = old })
	e := setup(t)
	if code := e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil); code != 200 {
		t.Fatal("login")
	}
	closed := func(s *sseStream) bool {
		deadline := time.After(5 * time.Second)
		for {
			select {
			case _, ok := <-s.lines:
				if !ok {
					return true
				}
			case <-deadline:
				return false
			}
		}
	}
	// Logout.
	u := e.newUser("ssewatcher", nil, nil)
	s := u.sse(t)
	if c := u.do("POST", "/api/auth/logout", nil, nil); c != 204 && c != 200 {
		t.Fatalf("logout: %d", c)
	}
	if !closed(s) {
		t.Fatal("stream still open after logout")
	}
	// Demotion of an admin.
	a := e.newUser("sseadmin", nil, map[string]any{"role": "admin"})
	s = a.sse(t)
	if c := e.do("PATCH", "/api/users/"+a.id, map[string]any{"role": "user"}, nil); c != 200 {
		t.Fatalf("demote: %d", c)
	}
	if !closed(s) {
		t.Fatal("stream still open after demotion")
	}
}
