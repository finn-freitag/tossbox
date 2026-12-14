package events

// Failure and completion hooks for long-running operations. Each hook
// publishes an SSE event to its audience (and admins) and hands the event
// to the notifier (SetNotifier), which delivers it to notification
// channels (webhook, ntfy, email).

// Failure describes a failed (or finished) operation on a device.
type Failure struct {
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
	// What failed: a backup, artifact, template or move id.
	ID    string `json:"id"`
	Error string `json:"error"`
}

// Hook kinds (also the SSE event types).
const (
	KindBackupFailed  = "backup_failed"
	KindExportFailed  = "export_failed"
	KindCaptureFailed = "capture_failed"
	KindTemplateReady = "template_ready"
	KindMoveFailed    = "move_failed"
	KindMoveFinished  = "move_finished"
)

// Audience is who gets a hook's SSE event: the owner (admins always get a
// copy) and further users, e.g. those the device is shared with.
type Audience struct {
	OwnerID string
	Users   []string
}

// Notifier delivers hook events to notification channels. It must not
// block (core's notifier queues).
type Notifier interface {
	NotifyHook(kind string, to Audience, f Failure)
}

// SetNotifier sets the notifier the hooks forward to (nil = SSE only).
func (b *Broker) SetNotifier(n Notifier) {
	b.mu.Lock()
	b.notifier = n
	b.mu.Unlock()
}

func (b *Broker) hook(kind string, to Audience, f Failure) {
	b.Publish(kind, f, to.OwnerID, false)
	for _, u := range to.Users {
		if u != to.OwnerID {
			b.PublishTo(kind, f, u)
		}
	}
	b.mu.Lock()
	n := b.notifier
	b.mu.Unlock()
	if n != nil {
		n.NotifyHook(kind, to, f)
	}
}

// BackupFailed: a node could not create a backup.
func (b *Broker) BackupFailed(to Audience, f Failure) { b.hook(KindBackupFailed, to, f) }

// ExportFailed: a backup could not be stored off the node.
func (b *Broker) ExportFailed(to Audience, f Failure) { b.hook(KindExportFailed, to, f) }

// CaptureFailed: "save as template" failed (f.ID is the template).
func (b *Broker) CaptureFailed(to Audience, f Failure) { b.hook(KindCaptureFailed, to, f) }

// TemplateReady: "save as template" finished (f.ID is the template).
func (b *Broker) TemplateReady(to Audience, f Failure) { b.hook(KindTemplateReady, to, f) }

// MoveFailed: moving a device to another node failed and was rolled back.
func (b *Broker) MoveFailed(to Audience, f Failure) { b.hook(KindMoveFailed, to, f) }

// MoveFinished: a device now runs on another node.
func (b *Broker) MoveFinished(to Audience, f Failure) { b.hook(KindMoveFinished, to, f) }
