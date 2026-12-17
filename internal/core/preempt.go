package core

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/notify"
	"github.com/finn-freitag/tossbox/internal/scheduler"
	"github.com/finn-freitag/tossbox/internal/store"
)

// Preemption timing.
const (
	// StartPendingTimeout: how long a start waits for preempted devices to
	// stop before it is dropped.
	StartPendingTimeout = 5 * time.Minute
	// DefaultShedHold: host memory must stay above the threshold this long
	// before a device is shed.
	DefaultShedHold = 60 * time.Second
	// DefaultShedCooldown between two sheds on one node.
	DefaultShedCooldown = 2 * time.Minute
)

// deviceLoad is the scheduler's view of a device: a device that is on (or
// restarting, or waiting for room) counts for RAM and CPU. m is the
// device's running move, if any: the device can't be stopped by preemption
// meanwhile, and it counts by its power state from before the move (the
// export stops it on the source, a rollback turns it on again).
func deviceLoad(d *store.Device, m *store.Move) scheduler.DeviceLoad {
	l := scheduler.DeviceLoad{
		ID: d.ID, Name: d.Name, OwnerID: d.OwnerID, Driver: d.Driver, Res: d.Res, Stopped: !d.Reserving(),
		LicensePool: d.LicensePool, GPU: d.GPU, Priority: d.EffectivePriority(), PowerChangedAt: d.PowerChangedAt,
		Locked: d.Deleting || d.RestartPending,
	}
	if m != nil {
		// The export stops the device on the source; if the move fails it
		// goes back to its previous power state, so keep that reserved.
		l.Stopped = m.PrevPower == model.PowerStopped
		l.Locked = true
	}
	return l
}

// preemptor describes the caller for preemption: the device they want to
// start has the given effective priority.
func (s *Service) preemptor(p Principal, prio model.Priority, st model.Settings) scheduler.Preemptor {
	return scheduler.Preemptor{UserID: p.User.ID, Admin: p.IsAdmin(), Priority: prio, CrossUser: st.CrossUserPreemption}
}

// PreemptCandidate is a running device that could be stopped to make room.
type PreemptCandidate struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Hostname string         `json:"hostname"`
	Owner    OwnerRef       `json:"owner"`
	Priority model.Priority `json:"priority"`
	RAMMB    int64          `json:"ram_mb"`
	VCPUs    int            `json:"vcpus"`
	// Since: when the device was last started.
	Since time.Time `json:"since"`
}

// PreemptionInfo is the body field "preemption" of a 409 no_capacity.
type PreemptionInfo struct {
	// Possible: stopping Candidates frees enough room.
	Possible bool `json:"possible"`
	// Node is the node the device would run on.
	Node       *Ref               `json:"node,omitempty"`
	Candidates []PreemptCandidate `json:"candidates"`
	// FreedRAMMB is the RAM the candidates give back.
	FreedRAMMB int64 `json:"freed_ram_mb"`
}

// preemptionError is the 409 no_capacity answer: nothing fits, but
// stopping the listed devices would make room ("preempt": true in a retry
// does exactly that).
func (s *Service) preemptionError(ctx context.Context, msg string, nodeID string, victims []scheduler.DeviceLoad, possible bool) *model.Error {
	info := PreemptionInfo{Possible: possible, Candidates: []PreemptCandidate{}}
	if nodeID != "" {
		if n, err := s.store.GetNode(ctx, nodeID); err == nil {
			info.Node = &Ref{ID: n.ID, Name: n.Name}
		}
	}
	for _, v := range victims {
		d, err := s.store.GetDevice(ctx, v.ID)
		if err != nil {
			continue
		}
		info.Candidates = append(info.Candidates, PreemptCandidate{ID: d.ID, Name: d.Name, Hostname: d.Hostname,
			Owner: OwnerRef{ID: d.OwnerID, Username: d.OwnerName}, Priority: v.Priority, RAMMB: d.Res.RAMMB, VCPUs: d.Res.VCPUs, Since: d.PowerChangedAt})
		info.FreedRAMMB += d.Res.RAMMB
	}
	if possible {
		msg += fmt.Sprintf("; stopping %d running device(s) with lower priority would make room (retry with \"preempt\": true)", len(info.Candidates))
	}
	return &model.Error{Code: model.CodeNoCapacity, Msg: msg, HTTPStatus: http.StatusConflict, Details: map[string]any{"preemption": info}}
}

// stopPreempted stops the victims (graceful power-off through the spec) and
// returns their IDs. reason is shown with each device ("stopped by
// preemption"). actor is the user ID for the audit log ("" = the system).
func (s *Service) stopPreempted(ctx context.Context, actor string, victims []scheduler.DeviceLoad, reason string) []string {
	var ids []string
	for _, v := range victims {
		d, err := s.store.GetDevice(ctx, v.ID)
		if err != nil {
			continue
		}
		rcpt := s.preemptRecipients(ctx, d)
		ok, err := s.store.StopPreempted(ctx, d.ID, reason)
		if err != nil || !ok {
			continue
		}
		ids = append(ids, d.ID)
		d2, err := s.store.GetDevice(ctx, d.ID)
		if err != nil {
			continue
		}
		s.pushDevice(d2)
		s.publishDevice(ctx, d2)
		s.store.Audit(ctx, actor, "device.preempt", d.ID, map[string]any{"hostname": d.Hostname, "priority": v.Priority.String(), "reason": reason})
		s.log.Warn("device stopped by preemption", "device", d.ID, "hostname", d.Hostname, "owner", d.OwnerName, "priority", v.Priority.String(), "reason", reason)
		s.emitDeviceTo(ctx, rcpt, notify.DevicePreempted, d, notify.SeverityWarning, d.Name+" was stopped",
			fmt.Sprintf("The device %s (%s) was stopped by preemption: %s.", d.Name, d.Hostname, reason),
			map[string]string{"reason": reason, "priority": v.Priority.String()})
	}
	return ids
}

// preemptRecipients are the owner, the share recipients and all admins.
func (s *Service) preemptRecipients(ctx context.Context, d *store.Device) []notify.Recipient {
	rcpt := s.deviceRecipients(ctx, d)
	if users, err := s.store.ListUsers(ctx); err == nil {
		for _, u := range users {
			if u.Role == model.RoleAdmin && !slices.ContainsFunc(rcpt, func(r notify.Recipient) bool { return r.UserID == u.ID }) {
				rcpt = append(rcpt, notify.Recipient{UserID: u.ID})
			}
		}
	}
	return rcpt
}

// startDecision is the outcome of checking whether a stopped device may start.
type startDecision struct {
	// Victims have to be stopped first (empty: it fits).
	Victims []scheduler.DeviceLoad
}

// checkStart verifies that the stopped device d can be started: the owner's
// running quota and the node's RAM/CPU. If the node lacks capacity it plans
// the preemption the caller may do. s.createMu must be held.
func (s *Service) checkStart(ctx context.Context, p Principal, d *store.Device) (startDecision, error) {
	owner, err := s.store.GetUser(ctx, d.OwnerID)
	if err != nil {
		return startDecision{}, err
	}
	usage, err := s.Usage(ctx, d.OwnerID)
	if err != nil {
		return startDecision{}, err
	}
	if err := scheduler.CheckQuota(owner.Quota, usage, scheduler.QuotaRequest{Start: true, Res: d.Res}); err != nil {
		return startDecision{}, err
	}
	if d.NodeID == "" {
		return startDecision{}, nil
	}
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return startDecision{}, err
	}
	snaps, _, err := s.nodeSnapshots(ctx)
	if err != nil {
		return startDecision{}, err
	}
	i := slices.IndexFunc(snaps, func(n scheduler.Node) bool { return n.ID == d.NodeID })
	if i < 0 || snaps[i].Drivers[d.Driver].FixedSlots > 0 {
		return startDecision{}, nil
	}
	node := snaps[i]
	check := func(m scheduler.Node) string { return scheduler.FitRunning(&m, d.Res, st) }
	why := check(node)
	if why == "" {
		return startDecision{}, nil
	}
	msg := fmt.Sprintf("the node %s can't start %s: %s", node.Name, d.Name, why)
	victims, _, ok := scheduler.PlanPreemption(node, s.preemptor(p, d.EffectivePriority(), st), check)
	if !ok {
		return startDecision{}, s.preemptionError(ctx, msg, node.ID, nil, false)
	}
	return startDecision{Victims: victims}, s.preemptionError(ctx, msg, node.ID, victims, true)
}

// startDevice turns a stopped device on (power running), or queues the
// start behind a preemption. s.createMu is taken here. It returns true if
// the start is pending (the device starts when the preempted devices have
// stopped).
func (s *Service) startDevice(ctx context.Context, p Principal, d *store.Device, preempt bool) (pending bool, err error) {
	s.createMu.Lock()
	defer s.createMu.Unlock()
	if d.Reserving() {
		return d.StartPendingSince != nil, nil // already on, restarting or waiting
	}
	dec, err := s.checkStart(ctx, p, d)
	if err != nil {
		e := model.AsError(err)
		if len(dec.Victims) == 0 || !preempt || e.Code != model.CodeNoCapacity {
			return false, err
		}
	}
	if len(dec.Victims) == 0 {
		// Room for it: turn it on while still holding the lock.
		power := model.PowerRunning
		if err := s.store.UpdateDevice(ctx, d.ID, store.DeviceUpdate{Power: &power}); err != nil {
			return false, notFoundAsDeleting(err)
		}
		return false, nil
	}
	reason := "stopped to make room for " + d.Name
	ids := s.stopPreempted(ctx, p.User.ID, dec.Victims, reason)
	if err := s.store.QueueStart(ctx, d.ID, ids); err != nil {
		return false, notFoundAsDeleting(err)
	}
	s.log.Info("device start waits for preemption", "device", d.ID, "victims", len(ids))
	s.ProcessPendingStarts(ctx) // victims that already don't run
	return true, nil
}

// ProcessPendingStarts completes starts whose preempted devices have
// stopped, and drops those that waited too long (device.start_failed).
func (s *Service) ProcessPendingStarts(ctx context.Context) {
	devs, err := s.store.ListPendingStarts(ctx)
	if err != nil || len(devs) == 0 {
		return
	}
	for _, d := range devs {
		waiting := false
		for _, id := range d.StartWaitsFor {
			v, err := s.store.GetDevice(ctx, id)
			if err != nil {
				continue // deleted: its RAM is free
			}
			if v.Power == model.PowerRunning || !stoppedState(v.State) {
				waiting = true
				break
			}
		}
		switch {
		case !waiting:
			if ok, err := s.store.CompleteStart(ctx, d.ID); err == nil && ok {
				d2, err := s.store.GetDevice(ctx, d.ID)
				if err != nil {
					continue
				}
				s.pushDevice(d2)
				s.publishDevice(ctx, d2)
				s.store.Audit(ctx, "", "device.power", d.ID, map[string]any{"power": model.PowerRunning, "after_preemption": true})
				s.log.Info("device started after preemption", "device", d.ID, "hostname", d.Hostname)
			}
		case time.Since(*d.StartPendingSince) > StartPendingTimeout:
			if ok, err := s.store.CancelStart(ctx, d.ID); err == nil && ok {
				s.log.Warn("start after preemption timed out", "device", d.ID, "hostname", d.Hostname)
				s.store.Audit(ctx, "", "device.start_failed", d.ID, map[string]any{"reason": "preempted devices did not stop in time"})
				s.EmitDevice(ctx, notify.DeviceStartFailed, d, notify.SeverityError, d.Name+" could not be started",
					fmt.Sprintf("The device %s (%s) was waiting for devices stopped by preemption to shut down, but they didn't within %d minutes. It stays stopped; start it again.",
						d.Name, d.Hostname, int(StartPendingTimeout.Minutes())), nil)
				if d2, err := s.store.GetDevice(ctx, d.ID); err == nil {
					s.publishDevice(ctx, d2)
				}
			}
		}
	}
}

// stoppedState: the node reports that a device no longer runs.
func stoppedState(state string) bool {
	return state == "stopped" || state == "failed" || state == "destroyed" || state == "destroying"
}

// ---------------------------------------------------------------- shedding

// shedState tracks host memory pressure of one node.
type shedState struct {
	since    time.Time // above the threshold since (zero = below)
	lastShed time.Time
}

type shedder struct {
	mu       sync.Mutex
	nodes    map[string]*shedState
	hold     time.Duration
	cooldown time.Duration
	now      func() time.Time
}

func newShedder() *shedder {
	return &shedder{nodes: map[string]*shedState{}, hold: DefaultShedHold, cooldown: DefaultShedCooldown, now: time.Now}
}

// SetShedTiming changes how long host memory must stay above the threshold
// and the pause between two sheds, and the clock (tests).
func (s *Service) SetShedTiming(hold, cooldown time.Duration, now func() time.Time) {
	s.shed.mu.Lock()
	defer s.shed.mu.Unlock()
	s.shed.hold, s.shed.cooldown = hold, cooldown
	if now != nil {
		s.shed.now = now
	}
}

// checkMemoryPressure runs on every node heartbeat: if the host RAM stays
// at or above the admin's threshold for the hold time, the lowest-priority
// non-critical running device of the node is stopped (one at a time, then a
// cool-down), until the node is below the threshold again.
func (s *Service) checkMemoryPressure(ctx context.Context, nodeID string, u model.NodeUsage) {
	st := s.cachedSettings()
	sh := s.shed
	sh.mu.Lock()
	state := sh.nodes[nodeID]
	if state == nil {
		state = &shedState{}
		sh.nodes[nodeID] = state
	}
	reset := func() { state.since = time.Time{} }
	if !st.MemoryShedding {
		reset()
		sh.mu.Unlock()
		return
	}
	n, err := s.store.GetNode(ctx, nodeID)
	if err != nil {
		reset()
		sh.mu.Unlock()
		return
	}
	total := parseCaps(n.Capabilities).HostRAMMB
	if total <= 0 || u.HostRAMUsedMB <= 0 || float64(u.HostRAMUsedMB)*100/float64(total) < float64(st.MemoryShedThresholdPercent) {
		reset()
		sh.mu.Unlock()
		return
	}
	now := sh.now()
	if state.since.IsZero() {
		state.since = now
	}
	if now.Sub(state.since) < sh.hold || (!state.lastShed.IsZero() && now.Sub(state.lastShed) < sh.cooldown) {
		sh.mu.Unlock()
		return
	}
	state.lastShed = now
	sh.mu.Unlock()

	snaps, _, err := s.nodeSnapshots(ctx)
	if err != nil {
		return
	}
	i := slices.IndexFunc(snaps, func(m scheduler.Node) bool { return m.ID == nodeID })
	if i < 0 {
		return
	}
	v, ok := scheduler.ShedVictim(snaps[i])
	if !ok {
		s.log.Warn("node under memory pressure, but no device can be stopped", "node", n.Name)
		return
	}
	reason := fmt.Sprintf("host memory of node %s above %d%%", n.Name, st.MemoryShedThresholdPercent)
	s.stopPreempted(ctx, "", []scheduler.DeviceLoad{v}, reason)
	s.publishNode(ctx, nodeID)
}
