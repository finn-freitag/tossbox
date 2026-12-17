package core

import (
	"testing"

	"github.com/finn-freitag/tossbox/internal/store"
)

func schedBackups(states ...string) *store.Device {
	d := &store.Device{NodeID: "n1"}
	for i, st := range states {
		d.Backups = append(d.Backups, store.Backup{ID: string(rune('a' + i)), Scheduled: true, State: st, NodeID: "n1"})
	}
	return d
}

func pruneIDs(d *store.Device, keep int) string {
	var s string
	for _, b := range scheduledPrune(d, keep) {
		s += b.ID
	}
	return s
}

// Rotation never deletes the last ready backup while a newer one is
// pending, creating or failed.
func TestScheduledPruneKeepsLastReady(t *testing.T) {
	for name, tc := range map[string]struct {
		d    *store.Device
		keep int
		want string
	}{
		"pending new":       {schedBackups("ready", "pending"), 1, ""},
		"creating new":      {schedBackups("ready", "creating"), 1, ""},
		"failed new":        {schedBackups("ready", "failed"), 1, "b"},
		"failed new keep 2": {schedBackups("ready", "ready", "failed"), 2, "c"},
		"new ready":         {schedBackups("ready", "ready"), 1, "a"},
		"keep 2 pending":    {schedBackups("ready", "ready", "pending"), 2, ""},
		"keep 2 three":      {schedBackups("ready", "ready", "ready", "pending"), 2, "a"},
		"zero keep":         {schedBackups("ready", "pending"), 0, ""},
	} {
		if got := pruneIDs(tc.d, tc.keep); got != tc.want {
			t.Errorf("%s: pruned %q, want %q", name, got, tc.want)
		}
	}
	// A manual, internal or foreign-node backup is never touched.
	d := schedBackups("ready", "ready")
	d.Backups[0].Scheduled = false
	d.Backups[1].Internal = true
	d.Backups = append(d.Backups, store.Backup{ID: "z", Scheduled: true, State: "ready", NodeID: "other"})
	if got := pruneIDs(d, 1); got != "" {
		t.Errorf("pruned %q", got)
	}
	// The backup a restore still needs stays.
	d = schedBackups("ready", "ready")
	d.RestoreRevision, d.RestoreBackupID = 2, "a"
	if got := pruneIDs(d, 1); got != "" {
		t.Errorf("restore source pruned: %q", got)
	}
}
