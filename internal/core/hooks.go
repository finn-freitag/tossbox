package core

import (
	"context"
	"fmt"
	"time"

	"github.com/finn-freitag/tossbox/internal/events"
	"github.com/finn-freitag/tossbox/internal/notify"
	"github.com/finn-freitag/tossbox/internal/store"
)

// deviceAudience is the SSE audience of a device hook: the owner and the
// users the device is shared with at least as minRole (admins get every
// hook anyway).
func (s *Service) deviceAudience(ctx context.Context, d *store.Device, minRole DeviceRole) events.Audience {
	to := events.Audience{OwnerID: d.OwnerID}
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	shares, err := s.store.ListDeviceShares(qctx, d.ID)
	cancel()
	if err != nil {
		s.log.Debug("hook audience", "device", d.ID, "err", err)
	}
	for _, sh := range shares {
		if r, _ := ParseShareRole(sh.Role); r >= minRole && !sh.UserIsAdmin {
			to.Users = append(to.Users, sh.UserID)
		}
	}
	return to
}

// hookNotifier forwards the events hooks (events/hooks.go) to the
// notification emitter.
type hookNotifier struct{ s *Service }

// NotifyHook implements events.Notifier.
func (h hookNotifier) NotifyHook(kind string, to events.Audience, f events.Failure) {
	s := h.s
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ev := notify.Event{Data: map[string]string{"id": f.ID}}
	if f.Error != "" {
		ev.Data["error"] = f.Error
	}
	name := f.DeviceName
	if f.DeviceID != "" {
		if d, err := s.store.GetDevice(ctx, f.DeviceID); err == nil {
			ev.Device = &notify.DeviceRef{ID: d.ID, Name: d.Name, Hostname: d.Hostname, Owner: d.OwnerName, ExpiresAt: d.ExpiresAt}
			name = d.Name
		} else if name != "" {
			ev.Device = &notify.DeviceRef{ID: f.DeviceID, Name: name}
		}
	}
	for _, u := range append([]string{to.OwnerID}, to.Users...) {
		if u != "" {
			ev.Recipients = append(ev.Recipients, notify.Recipient{UserID: u})
		}
	}
	withErr := func(msg string) string {
		if f.Error != "" {
			return msg + " " + f.Error
		}
		return msg
	}
	switch kind {
	case events.KindBackupFailed:
		// backup.failed is sent by notifyStatus (also for viewers).
		return
	case events.KindExportFailed:
		ev.Type, ev.Severity = notify.BackupExportFailed, notify.SeverityError
		ev.Title = "Storing a backup of " + name + " off the node failed"
		ev.Message = withErr(fmt.Sprintf("A backup of %s could not be stored off the node.", name))
		ev.Data["artifact_id"] = f.ID
	case events.KindCaptureFailed:
		ev.Type, ev.Severity = notify.TemplateFailed, notify.SeverityError
		ev.Title = "Saving " + name + " as template failed"
		ev.Message = withErr(fmt.Sprintf("%s could not be saved as a template.", name))
		ev.Data["template_id"] = f.ID
	case events.KindTemplateReady:
		ev.Type, ev.Severity = notify.TemplateReady, notify.SeverityInfo
		ev.Title = "Template from " + name + " is ready"
		ev.Message = fmt.Sprintf("The template saved from %s can now be used to create devices.", name)
		ev.Data["template_id"] = f.ID
	case events.KindMoveFailed:
		ev.Type, ev.Severity = notify.DeviceMoveFailed, notify.SeverityError
		ev.Title = "Moving " + name + " failed"
		ev.Message = withErr(fmt.Sprintf("%s could not be moved to another node and stays where it was.", name))
		ev.Data["move_id"] = f.ID
		s.EmitAdmin(ctx, ev)
		return
	case events.KindMoveFinished:
		ev.Type, ev.Severity = notify.DeviceMoved, notify.SeverityInfo
		ev.Title = name + " moved to another node"
		ev.Message = fmt.Sprintf("%s now runs on another node; its address may have changed.", name)
		ev.Data["move_id"] = f.ID
		s.EmitAdmin(ctx, ev)
		return
	default:
		return
	}
	s.Emit(ctx, ev)
}
