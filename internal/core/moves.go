package core

// Moving devices between nodes (protocol v0.9 section 7) as a persistent
// state machine in device_moves. Every step is idempotent and derived from
// the database, so a dashboard restart just continues (runMoves every 30 s,
// plus immediately on node reports):
//
//	queued     waiting for a slot (at most movesPerSource per source node)
//	exporting  source S: power STOPPED + internal backup B with export to
//	           artifact A (one spec change: power first, then backup).
//	           Waits until A is complete in the artifact storage.
//	restoring  target T gets a DeviceSpec for the same device id (same
//	           hostname, ports, password) with restore {R, artifact A}.
//	           The device row stays on S until T reports restore_revision R
//	           without error (and ready, if it should run).
//	done       cutover: device row -> T (gateway routes follow), source
//	           gets DeleteDevice, A is deleted.
//	failed /   rollback: DeleteDevice on T, previous power on S, B and A
//	cancelled  deleted. S still has the device untouched.

import (
	"context"
	"errors"
	"slices"
	"time"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"github.com/google/uuid"

	"github.com/finn-freitag/tossbox/internal/events"
	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/scheduler"
	"github.com/finn-freitag/tossbox/internal/store"
)

// Move limits.
const (
	movesPerSource   = 2
	moveExportLimit  = 48 * time.Hour
	moveRestoreLimit = 24 * time.Hour
)

// MoveView is the API form of a move.
type MoveView struct {
	ID         string    `json:"id"`
	Device     Ref       `json:"device"`
	Owner      OwnerRef  `json:"owner"`
	Source     Ref       `json:"source"`
	Target     Ref       `json:"target"`
	State      string    `json:"state"`
	Drain      bool      `json:"drain"`
	Message    string    `json:"message,omitempty"`
	Error      string    `json:"error,omitempty"`
	DoneBytes  int64     `json:"done_bytes"`
	TotalBytes int64     `json:"total_bytes"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// UnmovableDevice is a device a drain can't move, with the reason.
type UnmovableDevice struct {
	Device Ref      `json:"device"`
	Owner  OwnerRef `json:"owner"`
	Driver string   `json:"driver"`
	Reason string   `json:"reason"`
}

// DrainView is the drain state of a node.
type DrainView struct {
	Node      *NodeView         `json:"node"`
	Moves     []*MoveView       `json:"moves"`
	Unmovable []UnmovableDevice `json:"unmovable"`
}

func (s *Service) moveView(ctx context.Context, m *store.Move, nodes map[string]nodeInfo) *MoveView {
	v := &MoveView{ID: m.ID, Device: Ref{ID: m.DeviceID}, Source: Ref{ID: m.SourceNodeID, Name: nodes[m.SourceNodeID].name},
		Target: Ref{ID: m.TargetNodeID, Name: nodes[m.TargetNodeID].name}, State: m.State, Drain: m.Drain,
		Message: m.Message, Error: m.Error, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt}
	if d, err := s.store.GetDevice(ctx, m.DeviceID); err == nil {
		v.Device.Name, v.Owner = d.Name, OwnerRef{ID: d.OwnerID, Username: d.OwnerName}
	}
	if m.State == store.MoveExporting && m.ArtifactID != "" {
		if a, err := s.store.GetArtifact(ctx, m.ArtifactID); err == nil {
			v.DoneBytes, v.TotalBytes = a.DoneBytes, a.TotalBytes
			if a.Message != "" {
				v.Message = "Source: " + a.Message
			}
		}
	}
	return v
}

// activeMove returns the device's running move or nil.
func (s *Service) activeMove(ctx context.Context, deviceID string) *store.Move {
	m, err := s.store.ActiveMove(ctx, deviceID)
	if err != nil {
		return nil
	}
	return m
}

// checkNotMoving rejects changes to a device that is being moved.
func (s *Service) checkNotMoving(ctx context.Context, d *store.Device) error {
	if m := s.activeMove(ctx, d.ID); m != nil {
		return model.Errf(model.CodeConflict, "the device is being moved to another node; try again when the move is done")
	}
	return nil
}

// movableReason explains why a device can't be moved ("" = movable).
func (s *Service) movableReason(ctx context.Context, d *store.Device, src model.NodeCapabilities) string {
	di := driverInfo(src, d.Driver)
	switch {
	case hasRunningExport(d):
		return "an off-node copy of a backup is being uploaded"
	case s.captureRunning(ctx, d.ID):
		return "a personal template is being captured"
	case d.Deleting:
		return "being deleted"
	case di.FixedSlots > 0 || d.Driver == "usb-phone" || d.Driver == "orchard":
		return "devices of the " + d.Driver + " driver are bound to their host; delete it or recreate it from its template"
	case !di.BackupArtifacts:
		return "the " + d.Driver + " driver on this node can't move devices (backup_artifacts; it may need a newer tb-agent)"
	case d.LicensePool != "":
		return "uses a key of the node's license pool " + d.LicensePool
	case d.RestoreRevision != d.RestoreAppliedRevision:
		return "a restore is in progress"
	}
	return ""
}

// hasRunningExport reports whether a user's backup of the device is still
// being copied off the node (the move's cutover would orphan it).
func hasRunningExport(d *store.Device) bool {
	return slices.ContainsFunc(d.Backups, func(b store.Backup) bool {
		return !b.Internal && b.Export != nil && b.Export.State == store.ArtifactPending
	})
}

func (s *Service) captureRunning(ctx context.Context, deviceID string) bool {
	caps, err := s.store.ListDeviceCaptures(ctx, deviceID)
	return err != nil || len(caps) > 0
}

// pickMoveTarget chooses a target node for a device (target "" = any).
func (s *Service) pickMoveTarget(ctx context.Context, d *store.Device, src model.NodeCapabilities, target string) (string, error) {
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return "", err
	}
	snaps, _, err := s.nodeSnapshots(ctx)
	if err != nil {
		return "", err
	}
	var svcs []string
	for _, svc := range d.Services {
		svcs = append(svcs, svc.Name)
	}
	req := scheduler.Request{
		Family: d.TemplateFamily, Drivers: []string{d.Driver}, NodeID: target, Res: d.Res, Services: svcs,
		NetworkPolicy: d.NetworkPolicy, GPU: d.GPU, Backend: deviceBackend(d.Params, d.TemplateSpec), NeedBackupArtifacts: true,
		ExcludeNodes: []string{d.NodeID},
		// A stopped device needs no RAM on the target (it does when started there).
		Stopped: !d.Reserving(),
	}
	if src.Arch != "" {
		req.Arch = []string{src.Arch}
	}
	if target == d.NodeID {
		return "", model.Errf(model.CodeValidation, "the device is already on that node")
	}
	p, err := scheduler.Pick(snaps, req, st)
	if err != nil {
		return "", err
	}
	return p.NodeID, nil
}

// MoveDevice moves a device to another node (admin). target "" lets the
// scheduler choose.
func (s *Service) MoveDevice(ctx context.Context, p Principal, id, target string) (*MoveView, error) {
	if !p.IsAdmin() {
		return nil, model.Errf(model.CodeForbidden, "only administrators can move devices")
	}
	d, _, err := s.AuthorizeDevice(ctx, p, id, RoleOwner)
	if err != nil {
		return nil, err
	}
	if target != "" {
		if _, err := s.getNode(ctx, target); err != nil {
			return nil, err
		}
	}
	m, err := s.queueMove(ctx, p, d, target, false)
	if err != nil {
		return nil, err
	}
	s.advanceMove(ctx, m.ID)
	if m, err = s.store.GetMove(ctx, m.ID); err != nil {
		return nil, err
	}
	return s.moveView(ctx, m, s.nodeIndex(ctx)), nil
}

func (s *Service) queueMove(ctx context.Context, p Principal, d *store.Device, target string, drain bool) (*store.Move, error) {
	if s.blobs == nil {
		return nil, model.Errf(model.CodeConflict, "moving devices needs off-node storage, which is not configured")
	}
	if s.activeMove(ctx, d.ID) != nil {
		return nil, model.Errf(model.CodeConflict, "the device is already being moved")
	}
	n, err := s.store.GetNode(ctx, d.NodeID)
	if err != nil {
		return nil, model.Errf(model.CodeConflict, "the device has no node")
	}
	src := parseCaps(n.Capabilities)
	if why := s.movableReason(ctx, d, src); why != "" {
		return nil, model.Errf(model.CodeConflict, "the device can't be moved: %s", why)
	}
	if !s.link.Online(d.NodeID) {
		return nil, model.Errf(model.CodeConflict, "the device's node %s is offline", n.Name)
	}
	s.createMu.Lock()
	defer s.createMu.Unlock()
	t, err := s.pickMoveTarget(ctx, d, src, target)
	if err != nil {
		return nil, err
	}
	m := &store.Move{ID: uuid.NewString(), DeviceID: d.ID, SourceNodeID: d.NodeID, TargetNodeID: t, Drain: drain,
		PrevPower: d.Power, RequestedBy: p.User.ID}
	if err := s.store.InsertMove(ctx, m); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, model.Errf(model.CodeConflict, "the device is already being moved")
		}
		return nil, err
	}
	s.store.Audit(ctx, p.User.ID, "device.move", d.ID, map[string]any{"hostname": d.Hostname, "from": d.NodeID, "to": t, "drain": drain})
	s.log.Info("device move queued", "device", d.ID, "from", d.NodeID, "to", t)
	return m, nil
}

// runMoves advances all running moves (also after a restart).
func (s *Service) runMoves(ctx context.Context) {
	moves, err := s.store.ListActiveMoves(ctx)
	if err != nil {
		s.log.Warn("list moves", "err", err)
		return
	}
	for _, m := range moves {
		s.advanceMove(ctx, m.ID)
	}
}

// advanceMove performs the next step of a move if its condition is met.
func (s *Service) advanceMove(ctx context.Context, id string) {
	s.moveMu.Lock()
	defer s.moveMu.Unlock()
	m, err := s.store.GetMove(ctx, id)
	if err != nil || !m.Active() {
		return
	}
	d, err := s.store.GetDevice(ctx, m.DeviceID)
	if err != nil {
		return
	}
	if d.Deleting {
		s.rollbackMove(ctx, m, d, store.MoveCancelled, "the device was deleted")
		return
	}
	switch m.State {
	case store.MoveQueued:
		moves, err := s.store.ListActiveMoves(ctx)
		if err != nil {
			return
		}
		running := 0
		for _, o := range moves {
			if o.SourceNodeID == m.SourceNodeID && o.State != store.MoveQueued {
				running++
			}
		}
		if running >= movesPerSource || !s.link.Online(m.SourceNodeID) {
			return
		}
		bid := uuid.NewString()
		a := s.backupArtifact(d, bid, "Move of "+d.Name, store.ArtifactPurposeMove)
		if err := s.store.StartMoveExport(ctx, m, bid, a); err != nil {
			if errors.Is(err, store.ErrMoveChanged) {
				return // rolled back or advanced concurrently
			}
			s.rollbackMove(ctx, m, d, store.MoveFailed, "starting the move failed: "+err.Error())
			return
		}
		s.log.Info("device move: exporting", "device", d.ID, "move", m.ID)
		s.afterMoveChange(ctx, d.ID)
	case store.MoveExporting:
		b := d.Backup(m.BackupID)
		a, aerr := s.store.GetArtifact(ctx, m.ArtifactID)
		switch {
		case b == nil || aerr != nil:
			s.rollbackMove(ctx, m, d, store.MoveFailed, "the move backup disappeared")
		case b.State == store.BackupFailed:
			s.rollbackMove(ctx, m, d, store.MoveFailed, "backup on the source node failed: "+b.Error)
		case a.State == store.ArtifactFailed:
			s.rollbackMove(ctx, m, d, store.MoveFailed, "uploading the backup failed: "+a.Error)
		case a.State == store.ArtifactReady:
			if err := s.store.StartMoveRestore(ctx, m.ID, d.RestoreRevision+1); err != nil {
				return
			}
			s.log.Info("device move: restoring on target", "device", d.ID, "move", m.ID)
			s.pushMoveTarget(ctx, d, m.TargetNodeID)
			s.publishDevice(ctx, d)
		case time.Since(m.PhaseAt) > moveExportLimit:
			s.rollbackMove(ctx, m, d, store.MoveFailed, "the source node didn't finish the backup in time")
		}
	case store.MoveRestoring:
		switch {
		case m.TargetRestoreRev == m.RestoreRevision && m.TargetRestoreErr != "":
			s.rollbackMove(ctx, m, d, store.MoveFailed, "restore on the target node failed: "+m.TargetRestoreErr)
		case m.TargetRestoreRev == m.RestoreRevision && m.TargetState == "failed":
			s.rollbackMove(ctx, m, d, store.MoveFailed, "the device failed on the target node")
		case m.TargetRestoreRev == m.RestoreRevision && (m.PrevPower == model.PowerStopped || m.TargetReady):
			s.cutoverMove(ctx, m, d)
		case time.Since(m.PhaseAt) > moveRestoreLimit:
			s.rollbackMove(ctx, m, d, store.MoveFailed, "the target node didn't finish the restore in time")
		}
	}
}

func (s *Service) afterMoveChange(ctx context.Context, deviceID string) {
	if d, err := s.store.GetDevice(ctx, deviceID); err == nil {
		s.pushDevice(d)
		s.publishDevice(ctx, d)
	}
}

// pushMoveTarget sends the target node the device spec with the restore.
func (s *Service) pushMoveTarget(ctx context.Context, d *store.Device, target string) {
	spec, _, err := s.specForNode(ctx, d, target)
	if err != nil || spec == nil {
		s.log.Warn("move target spec", "device", d.ID, "err", err)
		return
	}
	s.link.Send(target, &agentv1.DashboardMessage{Msg: &agentv1.DashboardMessage_ApplyDevice{ApplyDevice: &agentv1.ApplyDevice{Device: spec}}})
}

func (s *Service) cutoverMove(ctx context.Context, m *store.Move, d *store.Device) {
	if err := s.store.CutoverMove(ctx, m); err != nil {
		s.log.Warn("move cutover", "move", m.ID, "err", err)
		return
	}
	s.log.Info("device moved", "device", d.ID, "from", m.SourceNodeID, "to", m.TargetNodeID)
	s.SyncGateway(ctx) // route to the target before the source copy goes away
	s.link.Send(m.SourceNodeID, &agentv1.DashboardMessage{Msg: &agentv1.DashboardMessage_DeleteDevice{DeleteDevice: &agentv1.DeleteDevice{DeviceId: d.ID}}})
	s.store.RevokeDeviceArtifactTokens(ctx, d.ID, m.SourceNodeID)
	if a, err := s.store.GetArtifact(ctx, m.ArtifactID); err == nil {
		s.deleteArtifact(ctx, a)
	}
	s.afterMoveChange(ctx, d.ID)
	s.publishNode(ctx, m.SourceNodeID)
	s.publishNode(ctx, m.TargetNodeID)
	s.store.Audit(ctx, "", "device.moved", d.ID, map[string]any{"hostname": d.Hostname, "from": m.SourceNodeID, "to": m.TargetNodeID})
	s.events.MoveFinished(s.deviceAudience(ctx, d, RoleViewer), events.Failure{DeviceID: d.ID, DeviceName: d.Name, ID: m.ID})
}

func (s *Service) rollbackMove(ctx context.Context, m *store.Move, d *store.Device, state, msg string) {
	if m.State == store.MoveRestoring {
		s.link.Send(m.TargetNodeID, &agentv1.DashboardMessage{Msg: &agentv1.DashboardMessage_DeleteDevice{DeleteDevice: &agentv1.DeleteDevice{DeviceId: m.DeviceID}}})
	}
	s.store.RevokeDeviceArtifactTokens(ctx, m.DeviceID, m.TargetNodeID)
	if err := s.store.RollbackMove(ctx, m, state, msg); err != nil {
		s.log.Warn("move rollback", "move", m.ID, "err", err)
		return
	}
	if m.ArtifactID != "" {
		if a, err := s.store.GetArtifact(ctx, m.ArtifactID); err == nil {
			s.deleteArtifact(ctx, a)
		}
	}
	s.log.Warn("device move rolled back", "device", m.DeviceID, "move", m.ID, "state", state, "reason", msg)
	if !d.Deleting {
		s.afterMoveChange(ctx, d.ID)
	}
	s.store.Audit(ctx, "", "device.move_"+state, m.DeviceID, map[string]any{"reason": msg})
	if state == store.MoveFailed {
		s.events.MoveFailed(s.deviceAudience(ctx, d, RoleViewer), events.Failure{DeviceID: d.ID, DeviceName: d.Name, ID: m.ID, Error: msg})
	}
}

// CancelMove stops a move and rolls it back (admin). A move that has
// already cut over can't be cancelled.
func (s *Service) CancelMove(ctx context.Context, p Principal, id string) (*MoveView, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, model.Errf(model.CodeNotFound, "move not found")
	}
	s.moveMu.Lock()
	m, err := s.store.GetMove(ctx, id)
	if err != nil {
		s.moveMu.Unlock()
		return nil, model.Errf(model.CodeNotFound, "move not found")
	}
	if !m.Active() {
		s.moveMu.Unlock()
		return nil, model.Errf(model.CodeConflict, "the move is %s", m.State)
	}
	d, err := s.store.GetDevice(ctx, m.DeviceID)
	if err == nil {
		s.rollbackMove(ctx, m, d, store.MoveCancelled, "cancelled by "+p.User.Username)
	}
	s.moveMu.Unlock()
	m, _ = s.store.GetMove(ctx, id)
	return s.moveView(ctx, m, s.nodeIndex(ctx)), nil
}

// ListMoves returns moves of the last 7 days and all running ones (admin).
func (s *Service) ListMoves(ctx context.Context, nodeID string) ([]*MoveView, error) {
	list, err := s.store.ListMoves(ctx, nodeID, time.Now().AddDate(0, 0, -7))
	if err != nil {
		return nil, err
	}
	nodes := s.nodeIndex(ctx)
	out := []*MoveView{}
	for _, m := range list {
		out = append(out, s.moveView(ctx, m, nodes))
	}
	return out, nil
}

// moveTargetStatus handles a status the target node of a running move
// reports for the device. It returns false if no move expects it.
func (s *Service) moveTargetStatus(ctx context.Context, nodeID string, st *agentv1.DeviceStatus) bool {
	m := s.activeMove(ctx, st.GetDeviceId())
	if m == nil || m.TargetNodeID != nodeID || m.State != store.MoveRestoring {
		return false
	}
	msg := st.GetMessage()
	if msg != "" {
		msg = "Target: " + msg
	}
	if err := s.store.SetMoveTargetStatus(ctx, m.ID, StateName(st.GetState()), st.GetReady(), st.GetRestoreRevision(), st.GetRestoreError(), msg); err != nil {
		return true
	}
	if len(st.GetTokenRejectedArtifacts()) > 0 && s.handleRejectedTokens(ctx, m.DeviceID, nodeID, st.GetTokenRejectedArtifacts()) {
		if d, err := s.store.GetDevice(ctx, m.DeviceID); err == nil {
			s.pushMoveTarget(ctx, d, nodeID)
		}
	}
	s.advanceMove(ctx, m.ID)
	if d, err := s.store.GetDevice(ctx, m.DeviceID); err == nil {
		s.publishDevice(ctx, d)
	}
	return true
}

// moveTargetSpecs returns the specs a (re)connecting node must keep for
// devices being moved onto it.
func (s *Service) moveTargetSpecs(ctx context.Context, nodeID string) []*agentv1.DeviceSpec {
	moves, err := s.store.ListActiveMoves(ctx)
	if err != nil {
		return nil
	}
	var out []*agentv1.DeviceSpec
	for _, m := range moves {
		if m.TargetNodeID != nodeID || m.State != store.MoveRestoring {
			continue
		}
		d, err := s.store.GetDevice(ctx, m.DeviceID)
		if err != nil {
			continue
		}
		if spec, _, err := s.specForNode(ctx, d, nodeID); err == nil && spec != nil {
			out = append(out, spec)
		}
	}
	return out
}

// moveArtifactReady is the artifact hook for move backups.
func (s *Service) moveArtifactReady(ctx context.Context, a *store.Artifact) {
	if a.Purpose != store.ArtifactPurposeMove {
		return
	}
	if m := s.activeMove(ctx, a.SourceDeviceID); m != nil && m.ArtifactID == a.ID {
		s.advanceMove(ctx, m.ID)
	}
}

// moveExportFailed reacts to a failed export of a move backup.
func (s *Service) moveExportFailed(ctx context.Context, deviceID, artifactID, _ string) {
	if m := s.activeMove(ctx, deviceID); m != nil && m.ArtifactID == artifactID {
		s.advanceMove(ctx, m.ID)
	}
}

// moveBackupFailed reacts to backup states of the source node.
func (s *Service) advanceDeviceMove(ctx context.Context, deviceID string) {
	if m := s.activeMove(ctx, deviceID); m != nil {
		s.advanceMove(ctx, m.ID)
	}
}

// cancelMoveForDelete stops a move of a device that is being deleted;
// the target node removes its copy.
func (s *Service) cancelMoveForDelete(ctx context.Context, d *store.Device) {
	m := s.activeMove(ctx, d.ID)
	if m == nil {
		return
	}
	s.moveMu.Lock()
	defer s.moveMu.Unlock()
	if m, err := s.store.GetMove(ctx, m.ID); err == nil && m.Active() {
		dd := *d
		dd.Deleting = true // no spec push to the source: it gets DeleteDevice
		s.rollbackMove(ctx, m, &dd, store.MoveCancelled, "the device was deleted")
	}
}

// ---------------------------------------------------------------- drain

// DrainNode marks a node as draining (no new devices) and moves every
// movable device to other nodes. Devices that can't be moved are listed.
func (s *Service) DrainNode(ctx context.Context, p Principal, nodeID string) (*DrainView, error) {
	if _, err := s.getNode(ctx, nodeID); err != nil {
		return nil, err
	}
	if err := s.store.SetNodeDraining(ctx, nodeID, true); err != nil {
		return nil, err
	}
	s.store.Audit(ctx, p.User.ID, "node.drain", nodeID, nil)
	devs, err := s.store.ListNodeDevices(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	for _, d := range devs {
		if d.Deleting || s.activeMove(ctx, d.ID) != nil {
			continue
		}
		if _, err := s.queueMove(ctx, p, d, "", true); err != nil {
			s.log.Info("drain: device not moved", "device", d.ID, "reason", model.AsError(err).Msg)
		}
	}
	s.runMoves(ctx)
	s.publishNode(ctx, nodeID)
	return s.DrainStatus(ctx, nodeID)
}

// UndrainNode lets the node take new devices again and cancels moves of
// the drain that haven't started yet (running ones finish).
func (s *Service) UndrainNode(ctx context.Context, p Principal, nodeID string) (*DrainView, error) {
	if _, err := s.getNode(ctx, nodeID); err != nil {
		return nil, err
	}
	if err := s.store.SetNodeDraining(ctx, nodeID, false); err != nil {
		return nil, err
	}
	s.cancelQueuedDrainMoves(ctx, nodeID)
	s.store.Audit(ctx, p.User.ID, "node.undrain", nodeID, nil)
	s.publishNode(ctx, nodeID)
	return s.DrainStatus(ctx, nodeID)
}

// cancelQueuedDrainMoves rolls back the queued moves of a drain. Under
// moveMu (like advanceMove) with the move re-read, so a move that has just
// started isn't rolled back from a stale view.
func (s *Service) cancelQueuedDrainMoves(ctx context.Context, nodeID string) {
	moves, err := s.store.ListActiveMoves(ctx)
	if err != nil {
		return
	}
	for _, m := range moves {
		if m.SourceNodeID != nodeID || !m.Drain || m.State != store.MoveQueued {
			continue
		}
		s.moveMu.Lock()
		cur, err := s.store.GetMove(ctx, m.ID)
		if err == nil && cur.State == store.MoveQueued {
			if d, err := s.store.GetDevice(ctx, cur.DeviceID); err == nil {
				s.rollbackMove(ctx, cur, d, store.MoveCancelled, "node no longer draining")
			}
		}
		s.moveMu.Unlock()
	}
}

// DrainStatus returns the node, its recent moves and the devices still on
// it that can't be moved (with the reason).
func (s *Service) DrainStatus(ctx context.Context, nodeID string) (*DrainView, error) {
	nv, err := s.GetNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	moves, err := s.ListMoves(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	n, err := s.store.GetNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	caps := parseCaps(n.Capabilities)
	devs, err := s.store.ListNodeDevices(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	v := &DrainView{Node: nv, Moves: moves, Unmovable: []UnmovableDevice{}}
	for _, d := range devs {
		if d.Deleting || slices.ContainsFunc(moves, func(m *MoveView) bool {
			return m.Device.ID == d.ID && (m.State == store.MoveQueued || m.State == store.MoveExporting || m.State == store.MoveRestoring)
		}) {
			continue
		}
		why := s.movableReason(ctx, d, caps)
		if why == "" {
			if _, err := s.pickMoveTarget(ctx, d, caps, ""); err != nil {
				why = model.AsError(err).Msg
			}
		}
		if why == "" {
			why = "not moved yet"
			for _, m := range moves {
				if m.Device.ID == d.ID && m.Error != "" {
					why = "last move failed: " + m.Error
					break
				}
			}
		}
		v.Unmovable = append(v.Unmovable, UnmovableDevice{Device: Ref{ID: d.ID, Name: d.Name}, Owner: OwnerRef{ID: d.OwnerID, Username: d.OwnerName}, Driver: d.Driver, Reason: why})
	}
	return v, nil
}
