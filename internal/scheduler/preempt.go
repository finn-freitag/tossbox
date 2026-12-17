package scheduler

import (
	"slices"
	"sort"

	"github.com/finn-freitag/tossbox/internal/model"
)

// Preemptor describes who wants capacity and which devices that caller may
// stop to get it.
type Preemptor struct {
	UserID string
	Admin  bool
	// Priority is the effective priority of the device that needs room.
	Priority model.Priority
	// CrossUser: devices of other users with a strictly lower priority may
	// be stopped too (admin setting cross_user_preemption).
	CrossUser bool
}

// May reports whether the caller may stop the running device v.
//
//   - Critical devices are never stopped, nor are devices that are stopped,
//     being deleted or being moved.
//   - Admins may stop anything below critical.
//   - Everyone else may stop their own devices, and with CrossUser the
//     devices of others, with a strictly lower priority than the device
//     that needs room.
func (p Preemptor) May(v DeviceLoad) bool {
	if v.Stopped || v.Locked || v.Priority >= model.PriorityCritical {
		return false
	}
	if p.Admin {
		return true
	}
	if v.OwnerID != p.UserID && !p.CrossUser {
		return false
	}
	return v.Priority < p.Priority
}

// PreemptLess orders preemption candidates: the one to stop first sorts
// first. Lowest priority first; among equals the most recently started one
// (it has the least work in it), then the one freeing the most RAM (fewer
// devices have to stop), then by ID for a stable order.
func PreemptLess(a, b DeviceLoad) bool {
	if a.Priority != b.Priority {
		return a.Priority < b.Priority
	}
	if !a.PowerChangedAt.Equal(b.PowerChangedAt) {
		return a.PowerChangedAt.After(b.PowerChangedAt)
	}
	if a.Res.RAMMB != b.Res.RAMMB {
		return a.Res.RAMMB > b.Res.RAMMB
	}
	return a.ID < b.ID
}

// withStopped returns a copy of n in which the given devices are stopped.
func withStopped(n Node, ids []string) Node {
	n.Devices = slices.Clone(n.Devices)
	for i := range n.Devices {
		if slices.Contains(ids, n.Devices[i].ID) {
			n.Devices[i].Stopped = true
		}
	}
	return n
}

// PlanPreemption finds devices to stop on node n so that check (which
// returns why something doesn't fit, "" = fits) passes. Candidates are the
// node's running devices p may stop. need is false if nothing has to stop;
// ok is false if even stopping every candidate isn't enough. The victims
// are a minimal set in preemption order: lowest priority first, and a
// victim is only included if the others don't suffice without it.
func PlanPreemption(n Node, p Preemptor, check func(Node) string) (victims []DeviceLoad, need, ok bool) {
	if check(n) == "" {
		return nil, false, true
	}
	var cands []DeviceLoad
	for _, d := range n.Devices {
		if n.Drivers[d.Driver].FixedSlots == 0 && d.ID != "" && p.May(d) {
			cands = append(cands, d)
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return PreemptLess(cands[i], cands[j]) })
	var ids []string
	fits := false
	for _, c := range cands {
		ids = append(ids, c.ID)
		if check(withStopped(n, ids)) == "" {
			fits = true
			break
		}
	}
	if !fits {
		return nil, true, false
	}
	// Drop victims that turned out not to be needed (latest first: they
	// are the ones with the highest priority).
	for i := len(ids) - 1; i >= 0; i-- {
		rest := slices.Delete(slices.Clone(ids), i, i+1)
		if check(withStopped(n, rest)) == "" {
			ids = rest
		}
	}
	for _, c := range cands {
		if slices.Contains(ids, c.ID) {
			victims = append(victims, c)
		}
	}
	return victims, true, true
}

// PickWithPreemption is Pick, falling back to a placement that needs
// running devices of p to stop. The returned victims are empty if the
// device fits as is. Among possible placements it prefers stopping the
// lowest-priority devices, then the fewest, then the least RAM.
func PickWithPreemption(nodes []Node, req Request, s model.Settings, p Preemptor) (Placement, []DeviceLoad, error) {
	pl, err := Pick(nodes, req, s)
	if err == nil {
		return pl, nil, nil
	}
	type cand struct {
		pl      Placement
		victims []DeviceLoad
		top     model.Priority
		ram     int64
	}
	var best *cand
	for i := range nodes {
		n := nodes[i]
		if req.NodeID != "" && n.ID != req.NodeID || slices.Contains(req.ExcludeNodes, n.ID) || !n.Online || n.Draining {
			continue
		}
		for _, drv := range req.Drivers {
			caps, ok := n.Drivers[drv]
			if !ok || caps.FixedSlots > 0 {
				continue
			}
			check := func(m Node) string { return Fit(m, drv, req, s) }
			victims, need, ok := PlanPreemption(n, p, check)
			if !ok || !need {
				continue
			}
			c := &cand{pl: Placement{n.ID, drv}, victims: victims}
			for _, v := range victims {
				c.top = max(c.top, v.Priority)
				c.ram += v.Res.RAMMB
			}
			if best == nil || c.top < best.top || c.top == best.top && (len(c.victims) < len(best.victims) ||
				len(c.victims) == len(best.victims) && c.ram < best.ram) {
				best = c
			}
		}
	}
	if best == nil {
		return Placement{}, nil, err
	}
	return best.pl, best.victims, nil
}

// ShedVictim picks the device to stop on a node under host memory
// pressure: the running, stoppable device with the lowest priority
// (preemption order among equals). Critical devices are never chosen.
func ShedVictim(n Node) (DeviceLoad, bool) {
	var cands []DeviceLoad
	for _, d := range n.Devices {
		if d.ID != "" && !d.Stopped && !d.Locked && d.Priority < model.PriorityCritical && n.Drivers[d.Driver].FixedSlots == 0 {
			cands = append(cands, d)
		}
	}
	if len(cands) == 0 {
		return DeviceLoad{}, false
	}
	sort.SliceStable(cands, func(i, j int) bool { return PreemptLess(cands[i], cands[j]) })
	return cands[0], true
}
