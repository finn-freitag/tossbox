package events

// Failure and completion hooks for long-running operations. For now they
// publish an SSE event to the owner (and admins); a notification emitter
// (e-mail, push, ...) can hook in here without touching the call sites.

// Failure describes a failed operation on a device.
type Failure struct {
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
	// What failed: a backup, artifact or move id.
	ID    string `json:"id"`
	Error string `json:"error"`
}

// BackupFailed: a node could not create a backup.
func (b *Broker) BackupFailed(ownerID string, f Failure) {
	b.Publish("backup_failed", f, ownerID, false)
}

// ExportFailed: a backup could not be stored off the node.
func (b *Broker) ExportFailed(ownerID string, f Failure) {
	b.Publish("export_failed", f, ownerID, false)
}

// CaptureFailed: "save as template" failed.
func (b *Broker) CaptureFailed(ownerID string, f Failure) {
	b.Publish("capture_failed", f, ownerID, false)
}

// MoveFailed: moving a device to another node failed and was rolled back.
func (b *Broker) MoveFailed(ownerID string, f Failure) {
	b.Publish("move_failed", f, ownerID, false)
}

// MoveFinished: a device now runs on another node.
func (b *Broker) MoveFinished(ownerID string, f Failure) {
	b.Publish("move_finished", f, ownerID, false)
}
