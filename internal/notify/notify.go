// Package notify delivers notifications (device expires soon, device ready,
// backup failed, node offline, ...) to the notification channels of users and
// to global admin channels: webhooks (JSON POST, optionally HMAC signed),
// ntfy and email (SMTP).
//
// Emit never blocks: events go into a bounded queue that a worker fans out to
// the matching channels; deliveries run on a small worker pool and are
// retried with backoff. When a queue is full, events are dropped (and logged).
package notify

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/finn-freitag/tossbox/internal/store"
)

// EventType names an event; channels subscribe to event types.
type EventType string

// Event types.
const (
	DeviceExpiring EventType = "device.expiring" // TTL ends within the user's lead time
	DeviceReady    EventType = "device.ready"    // first ready after create / restore
	DeviceExpired  EventType = "device.expired"  // TTL ended, the device is being deleted
	DeviceDeleted  EventType = "device.deleted"  // deleted by a user
	DeviceFailed   EventType = "device.failed"   // entered the failed state
	BackupCreated  EventType = "backup.created"
	BackupFailed   EventType = "backup.failed"
	// BackupExportFailed: storing a backup off the node failed.
	BackupExportFailed EventType = "backup.export_failed"
	// TemplateReady / TemplateFailed: "save as template" finished / failed
	// (only to the template's owner).
	TemplateReady  EventType = "template.ready"
	TemplateFailed EventType = "template.failed"
	// DeviceMoved / DeviceMoveFailed: a move to another node finished /
	// failed and was rolled back (owner, shares and admins).
	DeviceMoved      EventType = "device.moved"
	DeviceMoveFailed EventType = "device.move_failed"
	// DevicePreempted: the device was stopped to make room for another one
	// or because its node ran out of memory (owner, shares and admins).
	DevicePreempted EventType = "device.preempted"
	// DeviceStartFailed: a start that waited for preempted devices to stop
	// timed out.
	DeviceStartFailed EventType = "device.start_failed"
	NodeOffline       EventType = "node.offline" // admins only
	NodeOnline        EventType = "node.online"  // admins only (after node.offline)
	Test              EventType = "test"
)

// UserEvents can be subscribed to by every user.
var UserEvents = []EventType{DeviceExpiring, DeviceReady, DeviceExpired, DeviceDeleted, DeviceFailed, BackupCreated, BackupFailed,
	BackupExportFailed, TemplateReady, TemplateFailed, DeviceMoved, DeviceMoveFailed, DevicePreempted, DeviceStartFailed}

// AdminEvents can be subscribed to by admins and global channels.
var AdminEvents = append(slices.Clone(UserEvents), NodeOffline, NodeOnline)

// Severity of an event.
const (
	SeverityInfo    = "info"
	SeverityWarning = "warning"
	SeverityError   = "error"
)

// DeviceRef describes the device an event is about.
type DeviceRef struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Hostname  string     `json:"hostname"`
	Owner     string     `json:"owner"` // username
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// NodeRef describes the node an event is about.
type NodeRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Recipient is a user who gets the event on their channels.
type Recipient struct {
	UserID string
	// CanExtend: the user may extend the device; expiry warnings then carry
	// a signed one-click extend link.
	CanExtend bool
}

// Event is something users may want to be notified about.
type Event struct {
	Type     EventType
	Severity string // info (default) | warning | error
	Title    string // short, e.g. "web-1 expires in 59 min"
	Message  string // one or two sentences
	Time     time.Time
	Device   *DeviceRef
	Node     *NodeRef
	// Recipients get the event on their own channels (if subscribed).
	// Global admin channels get every event they subscribed to.
	Recipients []Recipient
	// Data are extra fields for webhook consumers.
	Data map[string]string
}

// Message is a rendered event for one channel.
type Message struct {
	ID        string // delivery ID (stable across retries)
	Event     EventType
	Severity  string
	Title     string
	Body      string
	Time      time.Time
	Device    *DeviceRef
	Node      *NodeRef
	Data      map[string]string
	DeviceURL string // link to the device in the dashboard ("" without TOSSBOX_PUBLIC_URL)
	// ExtendURL is a signed one-click link that extends the device by one
	// hour (POST); ExtendPageURL is its confirmation page (GET).
	ExtendURL     string
	ExtendPageURL string
}

// Channel is a decoded channel ready for delivery.
type Channel struct {
	ID     string
	UserID string
	Type   string
	Config map[string]string
	Secret string
}

// Store is what the notifier needs from the database.
type Store interface {
	ListEnabledChannels(ctx context.Context, userIDs []string, global bool) ([]*store.NotificationChannel, error)
	RecordDelivery(ctx context.Context, id string, errMsg string) error
}

// Sender delivers a message to one channel type.
type Sender interface {
	Send(ctx context.Context, ch Channel, msg Message) error
}

// Links builds URLs for messages.
type Links interface {
	// DeviceURL returns the dashboard URL of a device ("" if unknown).
	DeviceURL(deviceID string) string
	// ExtendURLs returns a signed one-click extend link (POST) and its
	// confirmation page (GET) for a user and the device's current deadline.
	ExtendURLs(deviceID, userID string, deadline time.Time) (action, page string)
}

// Options configure a Notifier.
type Options struct {
	Store   Store
	Decrypt func(string) (string, error)
	Senders map[string]Sender // by channel type
	Links   Links
	Log     *slog.Logger
	// QueueSize bounds pending events and pending deliveries (default 256).
	QueueSize int
	// Workers deliver in parallel (default 4).
	Workers int
	// RetryDelays between attempts (default 10s, 1m, 5m).
	RetryDelays []time.Duration
	// Timeout per delivery attempt (default 15s).
	Timeout time.Duration
}

type job struct {
	ch      Channel
	msg     Message
	attempt int
}

// Notifier fans events out to channels.
type Notifier struct {
	o      Options
	events chan Event
	jobs   chan job

	startOnce sync.Once
}

// New creates a notifier; Start runs its workers.
func New(o Options) *Notifier {
	if o.QueueSize <= 0 {
		o.QueueSize = 256
	}
	if o.Workers <= 0 {
		o.Workers = 4
	}
	if o.RetryDelays == nil {
		o.RetryDelays = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute}
	}
	if o.Timeout <= 0 {
		o.Timeout = 15 * time.Second
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Decrypt == nil {
		o.Decrypt = func(s string) (string, error) { return s, nil }
	}
	return &Notifier{o: o, events: make(chan Event, o.QueueSize), jobs: make(chan job, o.QueueSize)}
}

// Start runs the workers until ctx ends (idempotent).
func (n *Notifier) Start(ctx context.Context) {
	n.startOnce.Do(func() {
		go n.fanout(ctx)
		for range n.o.Workers {
			go n.deliver(ctx)
		}
	})
}

// Emit queues an event for delivery. It never blocks: if the queue is full
// the event is dropped and logged.
func (n *Notifier) Emit(_ context.Context, ev Event) {
	if ev.Time.IsZero() {
		ev.Time = time.Now().UTC()
	}
	if ev.Severity == "" {
		ev.Severity = SeverityInfo
	}
	select {
	case n.events <- ev:
	default:
		n.o.Log.Warn("notification queue full, dropping event", "event", ev.Type)
	}
}

func (n *Notifier) fanout(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-n.events:
			n.dispatch(ctx, ev)
		}
	}
}

// dispatch resolves the channels of an event and queues their deliveries.
func (n *Notifier) dispatch(ctx context.Context, ev Event) {
	ids := make([]string, 0, len(ev.Recipients))
	byUser := map[string]Recipient{}
	for _, r := range ev.Recipients {
		if _, dup := byUser[r.UserID]; !dup {
			ids = append(ids, r.UserID)
		}
		byUser[r.UserID] = r
	}
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	chans, err := n.o.Store.ListEnabledChannels(qctx, ids, true)
	cancel()
	if err != nil {
		n.o.Log.Warn("notification channels", "event", ev.Type, "err", err)
		return
	}
	for _, c := range chans {
		if !slices.Contains(c.Events, string(ev.Type)) {
			continue
		}
		ch, err := n.decode(c)
		if err != nil {
			n.o.Log.Warn("notification channel secret unreadable", "channel", c.ID)
			continue
		}
		msg := n.render(ev, byUser[c.UserID], c.UserID != "")
		n.enqueue(job{ch: ch, msg: msg})
	}
}

func (n *Notifier) decode(c *store.NotificationChannel) (Channel, error) {
	sec, err := n.o.Decrypt(c.SecretEnc)
	if err != nil {
		return Channel{}, err
	}
	return Channel{ID: c.ID, UserID: c.UserID, Type: c.Type, Config: c.Config, Secret: sec}, nil
}

// render builds the message of an event for a user's channel (personal) or
// a global channel.
func (n *Notifier) render(ev Event, r Recipient, personal bool) Message {
	m := Message{
		ID: uuid.NewString(), Event: ev.Type, Severity: ev.Severity, Title: ev.Title, Body: ev.Message,
		Time: ev.Time, Device: ev.Device, Node: ev.Node, Data: ev.Data,
	}
	if ev.Device != nil && n.o.Links != nil {
		m.DeviceURL = n.o.Links.DeviceURL(ev.Device.ID)
		// Extend links only on personal channels of users who may extend.
		if ev.Type == DeviceExpiring && personal && r.CanExtend && ev.Device.ExpiresAt != nil {
			m.ExtendURL, m.ExtendPageURL = n.o.Links.ExtendURLs(ev.Device.ID, r.UserID, *ev.Device.ExpiresAt)
		}
	}
	return m
}

func (n *Notifier) enqueue(j job) {
	select {
	case n.jobs <- j:
	default:
		n.o.Log.Warn("notification delivery queue full, dropping", "channel", j.ch.ID, "event", j.msg.Event)
	}
}

func (n *Notifier) deliver(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-n.jobs:
			err := n.send(ctx, j.ch, j.msg)
			if err == nil {
				n.record(ctx, j.ch.ID, "")
				continue
			}
			if j.attempt < len(n.o.RetryDelays) {
				d := n.o.RetryDelays[j.attempt]
				j.attempt++
				n.o.Log.Info("notification failed, retrying", "channel", j.ch.ID, "event", j.msg.Event, "attempt", j.attempt, "in", d, "err", err)
				time.AfterFunc(d, func() {
					if ctx.Err() == nil {
						n.enqueue(j)
					}
				})
				continue
			}
			n.o.Log.Warn("notification failed", "channel", j.ch.ID, "event", j.msg.Event, "err", err)
			n.record(ctx, j.ch.ID, err.Error())
		}
	}
}

func (n *Notifier) record(ctx context.Context, id, msg string) {
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := n.o.Store.RecordDelivery(rctx, id, msg); err != nil {
		n.o.Log.Debug("record notification delivery", "channel", id, "err", err)
	}
}

func (n *Notifier) send(ctx context.Context, ch Channel, msg Message) error {
	s, ok := n.o.Senders[ch.Type]
	if !ok {
		return errors.New("channel type " + ch.Type + " is not available")
	}
	sctx, cancel := context.WithTimeout(ctx, n.o.Timeout)
	defer cancel()
	return s.Send(sctx, ch, msg)
}

// SendTest delivers a test message to a channel right away (no retries) and
// records the outcome. The returned error is safe to show to the user.
func (n *Notifier) SendTest(ctx context.Context, c *store.NotificationChannel) error {
	ch, err := n.decode(c)
	if err != nil {
		return errors.New("the channel's secret can't be decrypted; set it again")
	}
	msg := Message{
		ID: uuid.NewString(), Event: Test, Severity: SeverityInfo, Time: time.Now().UTC(),
		Title: "TossBox test notification", Body: "This channel works. You will get the events you selected here.",
	}
	err = n.send(ctx, ch, msg)
	if err != nil {
		n.record(ctx, c.ID, err.Error())
		return err
	}
	n.record(ctx, c.ID, "")
	return nil
}

// Sender returns the sender for a channel type (nil if unavailable).
func (n *Notifier) Sender(typ string) Sender { return n.o.Senders[typ] }
