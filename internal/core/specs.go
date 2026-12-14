package core

import (
	"context"
	"strings"
	"time"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"

	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/store"
)

// spec builds the DeviceSpec for the device's own node.
func (s *Service) spec(d *store.Device) (*agentv1.DeviceSpec, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sp, _, err := s.specForNode(ctx, d, d.NodeID)
	return sp, err
}

// specForNode builds the DeviceSpec of a device for a node: its own node,
// or the target node of a running move (restore from the move artifact).
// Artifact transfers get their tokens here; minted reports whether new
// tokens were issued (the caller should send the spec then).
func (s *Service) specForNode(ctx context.Context, d *store.Device, nodeID string) (spec *agentv1.DeviceSpec, minted bool, err error) {
	spec, err = s.baseSpec(d)
	if err != nil {
		return nil, false, err
	}
	ts := &tokenSet{s: s, ctx: ctx, nodeID: nodeID, deviceID: d.ID}

	if nodeID != d.NodeID {
		// Target of a move: same device id, hostname, ports and password;
		// created from the move artifact instead of the template image.
		m := s.activeMove(ctx, d.ID)
		if m == nil || m.TargetNodeID != nodeID || m.State != store.MoveRestoring {
			return nil, false, nil
		}
		spec.Power = agentv1.PowerState_POWER_STATE_RUNNING
		if m.PrevPower == model.PowerStopped {
			spec.Power = agentv1.PowerState_POWER_STATE_STOPPED
		}
		spec.Backups = nil
		spec.Restore = &agentv1.RestoreSpec{Revision: m.RestoreRevision}
		if m.TargetRestoreRev != m.RestoreRevision {
			spec.Restore.Artifact = &agentv1.ArtifactSource{ArtifactId: m.ArtifactID, DownloadToken: ts.get(m.ArtifactID, DirDownload, true)}
		}
		s.addImageToken(ctx, d, spec, ts)
		return spec, ts.minted, nil
	}

	// Backups stored on this node, with their off-node exports.
	for _, b := range d.Backups {
		if b.NodeID != "" && b.NodeID != nodeID {
			continue
		}
		bs := &agentv1.BackupSpec{BackupId: b.ID}
		if b.Export != nil {
			bs.Export = &agentv1.ArtifactTarget{ArtifactId: b.Export.ArtifactID,
				UploadToken: ts.get(b.Export.ArtifactID, DirUpload, b.Export.State == store.ArtifactPending)}
		}
		spec.Backups = append(spec.Backups, bs)
	}
	if d.RestoreRevision != 0 {
		spec.Restore = &agentv1.RestoreSpec{Revision: d.RestoreRevision, BackupId: d.RestoreBackupID}
		if d.RestoreArtifactID != "" {
			spec.Restore.BackupId = ""
			if d.RestoreAppliedRevision != d.RestoreRevision {
				spec.Restore.Artifact = &agentv1.ArtifactSource{ArtifactId: d.RestoreArtifactID, DownloadToken: ts.get(d.RestoreArtifactID, DirDownload, true)}
			}
		}
	}
	s.addImageToken(ctx, d, spec, ts)
	spec.ImageCaptures = s.captureSpecs(ctx, d, ts)
	return spec, ts.minted, nil
}

// addImageToken adds the download token of an artifact: template image.
func (s *Service) addImageToken(ctx context.Context, d *store.Device, spec *agentv1.DeviceSpec, ts *tokenSet) {
	img := spec.GetTemplate().GetImage()
	id, ok := strings.CutPrefix(img.GetUrl(), "artifact:")
	if !ok {
		return
	}
	if _, err := s.store.GetArtifact(ctx, id); err != nil {
		return // template deleted: the node has its own copy of the image
	}
	// The image is only downloaded while the device is being created.
	needed := d.State == "pending" || d.State == "provisioning" || ts.nodeID != d.NodeID
	img.DownloadToken = ts.get(id, DirDownload, needed)
}

// artifactHooks run when an upload is committed.
func (s *Service) artifactHooks() []func(context.Context, *store.Artifact) {
	return []func(context.Context, *store.Artifact){s.moveArtifactReady, s.templateArtifactReady}
}
