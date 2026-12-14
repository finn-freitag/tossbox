package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"github.com/google/uuid"

	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/store"
)

// Backup limits.
const (
	// MaxManualBackups is the number of manually created backups a device
	// may have (scheduled backups are limited by the schedule's keep).
	MaxManualBackups = 10
	// MaxBackupKeep bounds how many scheduled backups a schedule keeps.
	MaxBackupKeep = 30
	// MaxBackupIntervalHours bounds the schedule interval (30 days).
	MaxBackupIntervalHours = 720
	// DefaultBackupKeep is used when a schedule doesn't say.
	DefaultBackupKeep = 7
)

// BackupsView is the backup state of a device (part of DeviceView).
type BackupsView struct {
	// Supported: the device's driver on its node can create and restore backups.
	Supported bool `json:"supported"`
	// Items: oldest first.
	Items    []store.Backup     `json:"items"`
	Schedule BackupScheduleView `json:"schedule"`
	Restore  RestoreView        `json:"restore"`
}

// BackupScheduleView is a device's backup schedule.
type BackupScheduleView struct {
	IntervalHours int        `json:"interval_hours"` // 0 = no scheduled backups
	Keep          int        `json:"keep"`
	NextAt        *time.Time `json:"next_at"`
}

// RestoreView is the state of the last restore request.
type RestoreView struct {
	// Pending: the node hasn't applied the restore yet.
	Pending  bool   `json:"pending"`
	BackupID string `json:"backup_id,omitempty"`
	// Error: why the last restore failed.
	Error string `json:"error,omitempty"`
}

func backupsView(d *store.Device, supported bool) BackupsView {
	v := BackupsView{
		Supported: supported && !d.Deleting,
		Items:     d.Backups,
		Schedule:  BackupScheduleView{IntervalHours: d.BackupIntervalHours, Keep: d.BackupKeep, NextAt: d.BackupNextAt},
	}
	if v.Items == nil {
		v.Items = []store.Backup{}
	}
	if d.RestoreRevision != 0 {
		v.Restore.BackupID = d.RestoreBackupID
		if d.RestoreRevision != d.RestoreAppliedRevision {
			v.Restore.Pending = true
		} else {
			v.Restore.Error = d.RestoreError
		}
	}
	return v
}

func driverBackups(c model.NodeCapabilities, drv string) bool {
	for _, di := range c.Drivers {
		if di.Name == drv {
			return di.Backups
		}
	}
	return false
}

func (s *Service) backupsSupported(ctx context.Context, d *store.Device) bool {
	if d.NodeID == "" {
		return false
	}
	n, err := s.store.GetNode(ctx, d.NodeID)
	if err != nil {
		return false
	}
	return driverBackups(parseCaps(n.Capabilities), d.Driver)
}

func (s *Service) backupTarget(ctx context.Context, p Principal, id string) (*store.Device, error) {
	d, _, err := s.AuthorizeDevice(ctx, p, id, RoleManager)
	if err != nil {
		return nil, err
	}
	if d.Deleting {
		return nil, model.Errf(model.CodeConflict, "device is being deleted")
	}
	if !s.backupsSupported(ctx, d) {
		return nil, model.Errf(model.CodeConflict, "the %s driver on this device's node cannot back up devices (it needs a newer tb-agent)", d.Driver)
	}
	return d, nil
}

// afterBackupChange pushes the new spec and publishes the device.
func (s *Service) afterBackupChange(ctx context.Context, id string) (*DeviceView, error) {
	d, err := s.store.GetDevice(ctx, id)
	if err != nil {
		return nil, err
	}
	s.pushDevice(d)
	return s.publishDevice(ctx, d), nil
}

func notFoundAsDeleting(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return model.Errf(model.CodeConflict, "device is being deleted")
	}
	return err
}

// CreateBackup requests a new backup of the device; its node creates it
// (pausing a running device briefly). Returns the device with the backup in
// state "pending".
func (s *Service) CreateBackup(ctx context.Context, p Principal, id, name string) (*DeviceView, error) {
	d, err := s.backupTarget(ctx, p, id)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > 64 {
		return nil, model.Errf(model.CodeValidation, "backup name is longer than 64 characters")
	}
	manual := 0
	for _, b := range d.Backups {
		if !b.Scheduled {
			manual++
		}
	}
	if manual >= MaxManualBackups {
		return nil, model.Errf(model.CodeQuotaExceeded, "a device can have at most %d manual backups; delete one first", MaxManualBackups)
	}
	b := store.Backup{ID: uuid.NewString(), Name: name}
	if err := s.store.InsertBackup(ctx, d.ID, b); err != nil {
		return nil, notFoundAsDeleting(err)
	}
	s.store.Audit(ctx, p.User.ID, "device.backup_create", d.ID, map[string]any{"hostname": d.Hostname, "backup": b.ID, "name": name})
	return s.afterBackupChange(ctx, d.ID)
}

// DeleteBackup deletes a backup (also on the node).
func (s *Service) DeleteBackup(ctx context.Context, p Principal, id, backupID string) (*DeviceView, error) {
	d, _, err := s.AuthorizeDevice(ctx, p, id, RoleManager)
	if err != nil {
		return nil, err
	}
	if d.Backup(backupID) == nil {
		return nil, model.Errf(model.CodeNotFound, "backup not found")
	}
	if d.RestoreRevision != d.RestoreAppliedRevision && d.RestoreBackupID == backupID {
		return nil, model.Errf(model.CodeConflict, "the device is being restored from this backup")
	}
	if err := s.store.DeleteBackup(ctx, d.ID, backupID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.Errf(model.CodeNotFound, "backup not found")
		}
		return nil, err
	}
	s.store.Audit(ctx, p.User.ID, "device.backup_delete", d.ID, map[string]any{"hostname": d.Hostname, "backup": backupID})
	return s.afterBackupChange(ctx, d.ID)
}

// RestoreBackup resets the device to a backup: its node powers it off,
// replaces its disks with the backup and starts it again (if it is on).
// Everything changed since the backup is lost.
func (s *Service) RestoreBackup(ctx context.Context, p Principal, id, backupID string) (*DeviceView, error) {
	d, err := s.backupTarget(ctx, p, id)
	if err != nil {
		return nil, err
	}
	b := d.Backup(backupID)
	if b == nil {
		return nil, model.Errf(model.CodeNotFound, "backup not found")
	}
	if b.State != store.BackupReady {
		return nil, model.Errf(model.CodeConflict, "the backup is %s, only ready backups can be restored", b.State)
	}
	if d.RestoreRevision != d.RestoreAppliedRevision {
		return nil, model.Errf(model.CodeConflict, "the device is already being restored")
	}
	if err := s.store.RequestRestore(ctx, d.ID, backupID); err != nil {
		return nil, notFoundAsDeleting(err)
	}
	// The device becomes ready again after the restore: notify then.
	if err := s.store.RearmReadyNotification(ctx, d.ID); err != nil {
		s.log.Warn("rearm ready notification", "device", d.ID, "err", err)
	}
	s.store.Audit(ctx, p.User.ID, "device.backup_restore", d.ID, map[string]any{"hostname": d.Hostname, "backup": backupID})
	return s.afterBackupChange(ctx, d.ID)
}

// BackupScheduleRequest sets a device's backup schedule.
type BackupScheduleRequest struct {
	IntervalHours int `json:"interval_hours"` // 0 = off
	Keep          int `json:"keep"`           // 0 = default
}

// SetBackupSchedule turns scheduled backups on (first one after one
// interval), changes or turns them off. Existing scheduled backups are kept
// (when turned off) or pruned to keep at the next scheduled backup.
func (s *Service) SetBackupSchedule(ctx context.Context, p Principal, id string, req BackupScheduleRequest) (*DeviceView, error) {
	var d *store.Device
	var err error
	if req.IntervalHours == 0 {
		d, _, err = s.AuthorizeDevice(ctx, p, id, RoleManager) // turning it off works without support
	} else {
		d, err = s.backupTarget(ctx, p, id)
	}
	if err != nil {
		return nil, err
	}
	if req.IntervalHours < 0 || req.IntervalHours > MaxBackupIntervalHours {
		return nil, model.Errf(model.CodeValidation, "interval_hours must be between 1 and %d (0 = off)", MaxBackupIntervalHours)
	}
	if req.Keep == 0 {
		req.Keep = DefaultBackupKeep
	}
	if req.Keep < 1 || req.Keep > MaxBackupKeep {
		return nil, model.Errf(model.CodeValidation, "keep must be between 1 and %d", MaxBackupKeep)
	}
	var next *time.Time
	if req.IntervalHours > 0 {
		t := time.Now().Add(time.Duration(req.IntervalHours) * time.Hour)
		// Unchanged interval: keep the current plan.
		if d.BackupIntervalHours == req.IntervalHours && d.BackupNextAt != nil {
			t = *d.BackupNextAt
		}
		next = &t
	} else {
		req.Keep = 0
	}
	if err := s.store.SetBackupSchedule(ctx, d.ID, req.IntervalHours, req.Keep, next); err != nil {
		return nil, notFoundAsDeleting(err)
	}
	s.store.Audit(ctx, p.User.ID, "device.backup_schedule", d.ID, map[string]any{"hostname": d.Hostname, "interval_hours": req.IntervalHours, "keep": req.Keep})
	d, err = s.store.GetDevice(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	return s.publishDevice(ctx, d), nil
}

// RunBackupSchedules (run every 30 s by Run) creates due scheduled backups and prunes old ones.
func (s *Service) RunBackupSchedules(ctx context.Context) {
	now := time.Now()
	devs, err := s.store.ListDueBackupSchedules(ctx, now)
	if err != nil {
		s.log.Warn("list due backup schedules", "err", err)
		return
	}
	for _, d := range devs {
		next := now.Add(time.Duration(d.BackupIntervalHours) * time.Hour)
		if err := s.store.SetBackupSchedule(ctx, d.ID, d.BackupIntervalHours, d.BackupKeep, &next); err != nil {
			s.log.Warn("advance backup schedule", "device", d.ID, "err", err)
			continue
		}
		if err := s.scheduledBackup(ctx, d); err != nil {
			s.log.Warn("scheduled backup", "device", d.ID, "err", err)
		}
		if d2, err := s.store.GetDevice(ctx, d.ID); err == nil {
			s.pushDevice(d2)
			s.publishDevice(ctx, d2)
		}
	}
}

func (s *Service) scheduledBackup(ctx context.Context, d *store.Device) error {
	if !s.backupsSupported(ctx, d) {
		return errors.New("the device's driver cannot back up devices")
	}
	for _, b := range d.Backups {
		if b.Scheduled && (b.State == store.BackupPending || b.State == store.BackupCreating) {
			// The previous one hasn't finished (e.g. the node is offline):
			// don't pile up requests.
			return nil
		}
	}
	b := store.Backup{ID: uuid.NewString(), Name: "Scheduled", Scheduled: true}
	if err := s.store.InsertBackup(ctx, d.ID, b); err != nil {
		return err
	}
	s.log.Info("scheduled backup requested", "device", d.ID, "hostname", d.Hostname, "backup", b.ID)
	// Prune: keep the newest `keep` scheduled backups that didn't fail
	// (counting the new one), delete older and failed ones.
	keep := max(d.BackupKeep, 1)
	sched := []store.Backup{b}
	for _, x := range slices.Backward(d.Backups) {
		if x.Scheduled {
			sched = append(sched, x)
		}
	}
	kept := 0
	for _, x := range sched {
		if x.State == store.BackupFailed || kept >= keep {
			if x.State == store.BackupCreating || (d.RestoreRevision != d.RestoreAppliedRevision && d.RestoreBackupID == x.ID) {
				continue
			}
			if err := s.store.DeleteBackup(ctx, d.ID, x.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			continue
		}
		kept++
	}
	return nil
}

// backupStatuses converts node-reported backup states.
func backupStatuses(in []*agentv1.BackupStatus) []store.BackupStatus {
	out := make([]store.BackupStatus, 0, len(in))
	for _, b := range in {
		st := store.BackupStatus{ID: b.GetBackupId(), Message: b.GetMessage(), Error: b.GetError(), SizeMB: b.GetSizeMb()}
		if _, err := uuid.Parse(st.ID); err != nil {
			continue
		}
		switch b.GetState() {
		case agentv1.BackupState_BACKUP_STATE_CREATING:
			st.State = store.BackupCreating
		case agentv1.BackupState_BACKUP_STATE_READY:
			st.State = store.BackupReady
		case agentv1.BackupState_BACKUP_STATE_FAILED:
			st.State = store.BackupFailed
		default:
			st.State = store.BackupPending
		}
		if b.GetCreatedUnix() > 0 && st.State != store.BackupPending {
			t := time.Unix(b.GetCreatedUnix(), 0).UTC()
			st.CapturedAt = &t
		}
		out = append(out, st)
	}
	return out
}

// backupSpecs lists the device's backups for the agent.
func backupSpecs(d *store.Device) ([]*agentv1.BackupSpec, *agentv1.RestoreSpec) {
	var out []*agentv1.BackupSpec
	for _, b := range d.Backups {
		out = append(out, &agentv1.BackupSpec{BackupId: b.ID})
	}
	var r *agentv1.RestoreSpec
	if d.RestoreRevision != 0 {
		r = &agentv1.RestoreSpec{Revision: d.RestoreRevision, BackupId: d.RestoreBackupID}
	}
	return out, r
}
