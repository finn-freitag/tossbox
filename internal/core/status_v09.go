package core

import (
	"context"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"

	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/store"
)

// appliedResources converts DeviceStatus.applied_resources (nil = unknown).
func appliedResources(r *agentv1.Resources) *model.Resources {
	if r == nil {
		return nil
	}
	return &model.Resources{VCPUs: int(r.GetVcpus()), CPUCapPercent: int(r.GetCpuCapPercent()), RAMMB: r.GetRamMb(), StorageGB: r.GetStorageGb()}
}

// applyStatusV09 handles the v0.9 parts of a DeviceStatus from the
// device's node (d is the state before the report). It returns true if
// the device's spec must be sent again.
func (s *Service) applyStatusV09(ctx context.Context, d *store.Device, st *agentv1.DeviceStatus, state string) bool {
	push := s.applyBackupReports(ctx, d, st.GetBackups())
	if s.applyCaptureReports(ctx, d, st.GetImageCaptures()) {
		push = true
	}
	if len(st.GetTokenRejectedArtifacts()) > 0 && s.handleRejectedTokens(ctx, d.ID, d.NodeID, st.GetTokenRejectedArtifacts()) {
		push = true
	}
	// Restart to apply a resize: the device is stopped now, start it again.
	if d.RestartPending && d.Power == model.PowerStopped && state == "stopped" {
		if ok, err := s.store.FinishRestart(ctx, d.ID); err == nil && ok {
			push = true
		}
	}
	if m := s.activeMove(ctx, d.ID); m != nil && m.State == store.MoveExporting {
		s.advanceMove(ctx, m.ID)
	}
	return push
}

// deviceArtifactsGone cleans up when a device row is removed: its
// transfer tokens are revoked, unfinished exports and captures are
// dropped, finished off-node backups become orphans (kept per the
// retention setting).
func (s *Service) deviceArtifactsGone(ctx context.Context, d *store.Device) {
	if err := s.store.RevokeDeviceArtifactTokens(ctx, d.ID, ""); err != nil {
		s.log.Warn("revoke artifact tokens", "device", d.ID, "err", err)
	}
	if caps, err := s.store.ListDeviceCaptures(ctx, d.ID); err == nil {
		for _, t := range caps {
			s.store.DeleteUserTemplate(ctx, t.ID)
		}
	}
	list, err := s.store.ListDeviceArtifacts(ctx, d.ID)
	if err != nil {
		return
	}
	for _, a := range list {
		if a.State != store.ArtifactReady || a.Purpose == store.ArtifactPurposeMove {
			s.deleteArtifact(ctx, a)
		}
	}
	s.store.OrphanDeviceArtifacts(ctx, d.ID)
}
