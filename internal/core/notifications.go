package core

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/finn-freitag/tossbox/internal/actiontoken"
	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/notify"
	"github.com/finn-freitag/tossbox/internal/store"
)

// Notification limits.
const (
	MaxChannelsPerUser = 20
	// MaxExpiryLeadMinutes bounds the "expires soon" lead time (7 days).
	MaxExpiryLeadMinutes = 7 * 24 * 60
	// NodeOfflineGrace: node.offline is sent when a node stays offline this long.
	NodeOfflineGrace = 2 * time.Minute
)

// accounts holds the state of notifications, sharing and sign-on.
type accounts struct {
	notifier     *notify.Notifier
	signer       *actiontoken.Signer
	blockPrivate atomic.Bool

	mu           sync.Mutex
	offlineSent  map[string]bool        // node ID -> node.offline was sent
	offlineTimer map[string]*time.Timer // pending node.offline checks
}

func (s *Service) initAccounts(d Deps) {
	a := &accounts{signer: actiontoken.New(d.ActionKey), offlineSent: map[string]bool{}, offlineTimer: map[string]*time.Timer{}}
	s.acc = a
	block := a.blockPrivate.Load
	smtp := s.cfg.SMTP
	senders := map[string]notify.Sender{
		"webhook": notify.NewWebhook(block),
		"ntfy":    notify.NewNtfy(block),
		"email": notify.NewEmail(notify.SMTPConfig{Host: smtp.Host, Port: smtp.Port, Username: smtp.Username,
			Password: smtp.Password, From: smtp.From, TLS: smtp.TLS}),
	}
	for k, v := range d.Senders {
		senders[k] = v
	}
	a.notifier = notify.New(notify.Options{
		Store: s.store, Decrypt: s.box.Decrypt, Senders: senders, Links: links{s}, Log: s.log.With("component", "notify"),
		RetryDelays: d.NotifyRetryDelays,
	})
}

// Notifier returns the notification dispatcher.
func (s *Service) Notifier() *notify.Notifier { return s.acc.notifier }

// ActionSigner returns the signer of one-click action links.
func (s *Service) ActionSigner() *actiontoken.Signer { return s.acc.signer }

// refreshNotifySettings caches the settings the delivery path needs.
func (s *Service) refreshNotifySettings(ctx context.Context) {
	if st, err := s.store.GetSettings(ctx); err == nil {
		s.acc.blockPrivate.Store(st.NotifyBlockPrivateTargets)
	}
}

// links builds dashboard URLs for notifications.
type links struct{ s *Service }

func (l links) DeviceURL(id string) string {
	if l.s.cfg.PublicURL == "" {
		return ""
	}
	return l.s.cfg.PublicURL + "/devices/" + id
}

// ExtendURLs returns the signed one-click link. GET on it shows a
// confirmation page, POST extends (ntfy's http action POSTs directly).
func (l links) ExtendURLs(deviceID, userID string, deadline time.Time) (string, string) {
	if l.s.cfg.PublicURL == "" {
		return "", ""
	}
	exp := deadline
	if max := time.Now().Add(actiontoken.MaxLifetime); exp.After(max) {
		exp = max
	}
	tok := l.s.acc.signer.Sign(actiontoken.Claims{Action: actiontoken.ActionExtend, DeviceID: deviceID, UserID: userID, Hours: 1, Deadline: deadline, Expires: exp})
	u := l.s.cfg.PublicURL + "/action/extend?t=" + url.QueryEscape(tok)
	return u, u
}

// Emit queues a notification event (never blocks). Use EmitDevice for
// events about a device: it resolves the recipients.
func (s *Service) Emit(ctx context.Context, ev notify.Event) { s.acc.notifier.Emit(ctx, ev) }

// EmitDevice queues a notification about a device for its owner and the
// users it is shared with (managers also get extend links). Global admin
// channels get it too if they subscribed to the event type.
func (s *Service) EmitDevice(ctx context.Context, typ notify.EventType, d *store.Device, severity, title, message string, data map[string]string) {
	s.emitDeviceTo(ctx, s.deviceRecipients(ctx, d), typ, d, severity, title, message, data)
}

// deviceRecipients returns the owner and share recipients of a device
// (resolve them before deleting the device: shares go with it).
func (s *Service) deviceRecipients(ctx context.Context, d *store.Device) []notify.Recipient {
	rcpt := []notify.Recipient{{UserID: d.OwnerID, CanExtend: true}}
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	shares, err := s.store.ListDeviceShares(qctx, d.ID)
	cancel()
	if err != nil {
		s.log.Debug("notification recipients", "device", d.ID, "err", err)
	}
	for _, sh := range shares {
		rcpt = append(rcpt, notify.Recipient{UserID: sh.UserID, CanExtend: sh.Role == ShareManager || sh.UserIsAdmin})
	}
	return rcpt
}

func (s *Service) emitDeviceTo(ctx context.Context, rcpt []notify.Recipient, typ notify.EventType, d *store.Device, severity, title, message string, data map[string]string) {
	s.Emit(ctx, notify.Event{
		Type: typ, Severity: severity, Title: title, Message: message, Recipients: rcpt, Data: data,
		Device: &notify.DeviceRef{ID: d.ID, Name: d.Name, Hostname: d.Hostname, Owner: d.OwnerName, ExpiresAt: d.ExpiresAt},
	})
}

// EmitAdmin queues an event for admins: their own channels and the global
// channels (if subscribed).
func (s *Service) EmitAdmin(ctx context.Context, ev notify.Event) {
	if users, err := s.store.ListUsers(ctx); err == nil {
		for _, u := range users {
			if u.Role == model.RoleAdmin {
				ev.Recipients = append(ev.Recipients, notify.Recipient{UserID: u.ID})
			}
		}
	}
	s.Emit(ctx, ev)
}

func fmtLeft(d time.Duration) string {
	d = d.Round(time.Minute)
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	h := int(d.Hours())
	if m := int(d.Minutes()) % 60; m != 0 {
		return fmt.Sprintf("%d h %d min", h, m)
	}
	return fmt.Sprintf("%d h", h)
}

// NotifyExpiring sends "expires soon" once per expiry deadline (run every
// 30 s by Run; extending the TTL re-arms it).
func (s *Service) NotifyExpiring(ctx context.Context) {
	now := time.Now()
	devs, err := s.store.ListDevicesExpiringSoon(ctx, now)
	if err != nil {
		s.log.Warn("list expiring devices", "err", err)
		return
	}
	for _, d := range devs {
		ok, err := s.store.MarkExpiryNotified(ctx, d.ID, *d.ExpiresAt)
		if err != nil || !ok {
			continue
		}
		left := fmtLeft(d.ExpiresAt.Sub(now))
		s.EmitDevice(ctx, notify.DeviceExpiring, d, notify.SeverityWarning,
			fmt.Sprintf("%s expires in %s", d.Name, left),
			fmt.Sprintf("The device %s (%s) will be deleted in %s, at %s. Extend it to keep it.", d.Name, d.Hostname, left, d.ExpiresAt.UTC().Format("15:04 MST")),
			map[string]string{"expires_at": d.ExpiresAt.UTC().Format(time.RFC3339)})
	}
}

// notifyStatus compares a device before and after a node status update and
// sends ready / failed / backup notifications.
func (s *Service) notifyStatus(ctx context.Context, before, after *store.Device, readyNow bool, restoreApplied int64) {
	if after.Deleting {
		return
	}
	if readyNow && restoreApplied >= before.RestoreRevision {
		if ok, err := s.store.MarkReadyNotified(ctx, after.ID); err == nil && ok {
			s.EmitDevice(ctx, notify.DeviceReady, after, notify.SeverityInfo, after.Name+" is ready",
				fmt.Sprintf("The device %s (%s) is up and ready to use.", after.Name, after.Hostname), nil)
		}
	}
	if before.State != "failed" && after.State == "failed" {
		msg := fmt.Sprintf("The device %s (%s) failed.", after.Name, after.Hostname)
		if after.StatusMessage != "" {
			msg += " " + after.StatusMessage
		}
		s.EmitDevice(ctx, notify.DeviceFailed, after, notify.SeverityError, after.Name+" failed", msg,
			map[string]string{"status_message": after.StatusMessage})
	}
	old := map[string]string{}
	for _, b := range before.Backups {
		old[b.ID] = b.State
	}
	for _, b := range after.Backups {
		if b.Internal {
			continue // made by a move, hidden from users
		}
		name := b.Name
		if name == "" {
			name = "backup"
		}
		data := map[string]string{"backup_id": b.ID, "backup_name": b.Name}
		switch {
		case b.State == store.BackupReady && old[b.ID] != store.BackupReady:
			data["size_mb"] = fmt.Sprint(b.SizeMB)
			s.EmitDevice(ctx, notify.BackupCreated, after, notify.SeverityInfo, "Backup of "+after.Name+" created",
				fmt.Sprintf("The %s of %s (%s) is ready (%d MB).", name, after.Name, after.Hostname, b.SizeMB), data)
		case b.State == store.BackupFailed && old[b.ID] != store.BackupFailed:
			data["error"] = b.Error
			msg := fmt.Sprintf("The %s of %s (%s) failed.", name, after.Name, after.Hostname)
			if b.Error != "" {
				msg += " " + b.Error
			}
			s.EmitDevice(ctx, notify.BackupFailed, after, notify.SeverityError, "Backup of "+after.Name+" failed", msg, data)
		}
	}
}

// nodeWentOffline schedules node.offline if the node stays offline.
func (s *Service) nodeWentOffline(nodeID string) {
	a := s.acc
	a.mu.Lock()
	defer a.mu.Unlock()
	if t := a.offlineTimer[nodeID]; t != nil {
		t.Stop()
	}
	a.offlineTimer[nodeID] = time.AfterFunc(NodeOfflineGrace, func() {
		a.mu.Lock()
		delete(a.offlineTimer, nodeID)
		a.mu.Unlock()
		if s.link.Online(nodeID) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		n, err := s.store.GetNode(ctx, nodeID)
		if err != nil {
			return
		}
		a.mu.Lock()
		a.offlineSent[nodeID] = true
		a.mu.Unlock()
		s.EmitAdmin(ctx, notify.Event{Type: notify.NodeOffline, Severity: notify.SeverityError,
			Title: "Node " + n.Name + " is offline", Node: &notify.NodeRef{ID: n.ID, Name: n.Name},
			Message: fmt.Sprintf("The node %s (%s) has been disconnected for more than %s. Its devices are unreachable.", n.Name, n.Address, fmtLeft(NodeOfflineGrace))})
	})
}

// nodeCameOnline cancels a pending node.offline or sends node.online.
func (s *Service) nodeCameOnline(ctx context.Context, n *store.Node) {
	a := s.acc
	a.mu.Lock()
	if t := a.offlineTimer[n.ID]; t != nil {
		t.Stop()
		delete(a.offlineTimer, n.ID)
	}
	sent := a.offlineSent[n.ID]
	delete(a.offlineSent, n.ID)
	a.mu.Unlock()
	if sent {
		s.EmitAdmin(ctx, notify.Event{Type: notify.NodeOnline, Severity: notify.SeverityInfo,
			Title: "Node " + n.Name + " is back online", Node: &notify.NodeRef{ID: n.ID, Name: n.Name},
			Message: fmt.Sprintf("The node %s (%s) reconnected.", n.Name, n.Address)})
	}
}

// ---------------------------------------------------------------- channels

// ChannelView is the API representation of a notification channel. Secrets
// are never returned (has_secret tells whether one is set).
type ChannelView struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Type       string            `json:"type"`
	Global     bool              `json:"global"`
	Config     map[string]string `json:"config"`
	HasSecret  bool              `json:"has_secret"`
	Events     []string          `json:"events"`
	Enabled    bool              `json:"enabled"`
	CreatedAt  time.Time         `json:"created_at"`
	LastSentAt *time.Time        `json:"last_sent_at"`
	LastError  string            `json:"last_error"`
}

func channelView(c *store.NotificationChannel) *ChannelView {
	return &ChannelView{ID: c.ID, Name: c.Name, Type: c.Type, Global: c.UserID == "", Config: c.Config, HasSecret: c.SecretEnc != "",
		Events: c.Events, Enabled: c.Enabled, CreatedAt: c.CreatedAt, LastSentAt: c.LastSentAt, LastError: c.LastError}
}

// ChannelRequest creates (all fields) or updates (fields present) a channel.
type ChannelRequest struct {
	Name *string `json:"name"`
	Type string  `json:"type"` // create only: webhook | ntfy | email
	// Config: webhook {url}; ntfy {server, topic}; email {address}.
	Config map[string]string `json:"config"`
	// Secret: webhook signing secret or ntfy access token; "" removes it,
	// absent keeps it.
	Secret  *string   `json:"secret"`
	Events  *[]string `json:"events"`
	Enabled *bool     `json:"enabled"`
}

// NotificationSettings are a user's notification preferences.
type NotificationSettings struct {
	// ExpiryLeadMinutes: warn this long before a device expires (0 = never).
	ExpiryLeadMinutes int `json:"expiry_lead_minutes"`
	// Read-only: the event types the user may subscribe to and whether
	// email delivery is configured on the server.
	Events         []notify.EventType `json:"events"`
	EmailAvailable bool               `json:"email_available"`
	LinksAvailable bool               `json:"links_available"`
}

// channelOwner is the user ID that owns channels in scope ("" = global).
func channelOwner(p Principal, global bool) (string, error) {
	if !global {
		return p.User.ID, nil
	}
	if !p.IsAdmin() {
		return "", model.Errf(model.CodeForbidden, "admin only")
	}
	return "", nil
}

func allowedEvents(p Principal, global bool) []notify.EventType {
	if global || p.IsAdmin() {
		return notify.AdminEvents
	}
	return notify.UserEvents
}

// NotificationSettingsOf returns the caller's notification preferences.
func (s *Service) NotificationSettingsOf(p Principal) *NotificationSettings {
	return &NotificationSettings{ExpiryLeadMinutes: p.User.NotifyLeadMinutes, Events: allowedEvents(p, false),
		EmailAvailable: s.cfg.SMTP.Host != "", LinksAvailable: s.cfg.PublicURL != ""}
}

// SetNotificationSettings changes the caller's preferences.
func (s *Service) SetNotificationSettings(ctx context.Context, p Principal, req NotificationSettings) (*NotificationSettings, error) {
	if req.ExpiryLeadMinutes < 0 || req.ExpiryLeadMinutes > MaxExpiryLeadMinutes {
		return nil, model.Errf(model.CodeValidation, "expiry_lead_minutes must be between 0 (off) and %d", MaxExpiryLeadMinutes)
	}
	u := p.User
	u.NotifyLeadMinutes = req.ExpiryLeadMinutes
	if err := s.store.UpdateUser(ctx, u); err != nil {
		return nil, err
	}
	return s.NotificationSettingsOf(p), nil
}

// ListChannels returns the caller's channels (global: the admin channels).
func (s *Service) ListChannels(ctx context.Context, p Principal, global bool) ([]*ChannelView, error) {
	owner, err := channelOwner(p, global)
	if err != nil {
		return nil, err
	}
	l, err := s.store.ListChannels(ctx, owner)
	if err != nil {
		return nil, err
	}
	out := make([]*ChannelView, 0, len(l))
	for _, c := range l {
		out = append(out, channelView(c))
	}
	return out, nil
}

func (s *Service) getChannel(ctx context.Context, p Principal, global bool, id string) (*store.NotificationChannel, error) {
	owner, err := channelOwner(p, global)
	if err != nil {
		return nil, err
	}
	if _, err := uuid.Parse(id); err != nil {
		return nil, model.Errf(model.CodeNotFound, "channel not found")
	}
	c, err := s.store.GetChannel(ctx, owner, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, model.Errf(model.CodeNotFound, "channel not found")
	}
	return c, err
}

// applyChannel validates a request onto a channel.
func (s *Service) applyChannel(ctx context.Context, p Principal, c *store.NotificationChannel, req ChannelRequest, create bool) error {
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" || utf8.RuneCountInString(n) > 100 {
			return model.Errf(model.CodeValidation, "name is required (max 100 characters)")
		}
		c.Name = n
	} else if create {
		return model.Errf(model.CodeValidation, "name is required (max 100 characters)")
	}
	st, err := s.store.GetSettings(ctx)
	if err != nil {
		return err
	}
	if req.Config != nil || create {
		cfg := map[string]string{}
		get := func(k string) string { return strings.TrimSpace(req.Config[k]) }
		switch c.Type {
		case "webhook":
			u, err := notify.ValidateURL(get("url"), st.NotifyBlockPrivateTargets)
			if err != nil {
				return model.Errf(model.CodeValidation, "url: %v", err)
			}
			cfg["url"] = u.String()
		case "ntfy":
			server := strings.TrimRight(get("server"), "/")
			if server == "" {
				server = notify.DefaultNtfyServer
			}
			u, err := notify.ValidateURL(server, st.NotifyBlockPrivateTargets)
			if err != nil {
				return model.Errf(model.CodeValidation, "server: %v", err)
			}
			if !notify.ValidNtfyTopic(get("topic")) {
				return model.Errf(model.CodeValidation, "topic must be 1-64 letters, digits, - or _")
			}
			cfg["server"], cfg["topic"] = strings.TrimRight(u.String(), "/"), get("topic")
		case "email":
			if s.cfg.SMTP.Host == "" {
				return model.Errf(model.CodeValidation, "email notifications are not configured on this server (TOSSBOX_SMTP_HOST)")
			}
			a, err := notify.ValidEmail(get("address"))
			if err != nil {
				return model.Errf(model.CodeValidation, "address: %v", err)
			}
			cfg["address"] = a
		default:
			return model.Errf(model.CodeValidation, "type must be webhook, ntfy or email")
		}
		c.Config = cfg
	}
	if req.Secret != nil {
		sec := strings.TrimSpace(*req.Secret)
		if c.Type == "email" && sec != "" {
			return model.Errf(model.CodeValidation, "email channels have no secret")
		}
		if len(sec) > 512 || strings.ContainsAny(sec, "\r\n") {
			return model.Errf(model.CodeValidation, "secret must be a single line of at most 512 characters")
		}
		enc, err := s.box.Encrypt(sec)
		if err != nil {
			return err
		}
		c.SecretEnc = enc
	}
	if req.Events != nil {
		allowed := allowedEvents(p, c.UserID == "")
		evs := []string{}
		for _, e := range *req.Events {
			if !slices.Contains(allowed, notify.EventType(e)) {
				return model.Errf(model.CodeValidation, "unknown event %q", e)
			}
			if !slices.Contains(evs, e) {
				evs = append(evs, e)
			}
		}
		c.Events = evs
	} else if create {
		for _, e := range notify.UserEvents {
			c.Events = append(c.Events, string(e))
		}
	}
	if req.Enabled != nil {
		c.Enabled = *req.Enabled
	}
	return nil
}

// CreateChannel adds a channel for the caller (global: an admin channel).
func (s *Service) CreateChannel(ctx context.Context, p Principal, global bool, req ChannelRequest) (*ChannelView, error) {
	owner, err := channelOwner(p, global)
	if err != nil {
		return nil, err
	}
	existing, err := s.store.ListChannels(ctx, owner)
	if err != nil {
		return nil, err
	}
	if len(existing) >= MaxChannelsPerUser {
		return nil, model.Errf(model.CodeQuotaExceeded, "at most %d notification channels", MaxChannelsPerUser)
	}
	c := &store.NotificationChannel{ID: uuid.NewString(), UserID: owner, Type: req.Type, Enabled: true}
	if err := s.applyChannel(ctx, p, c, req, true); err != nil {
		return nil, err
	}
	if err := s.store.CreateChannel(ctx, c); err != nil {
		return nil, err
	}
	s.store.Audit(ctx, p.User.ID, "notification_channel.create", c.ID, map[string]any{"type": c.Type, "global": global})
	return channelView(c), nil
}

// UpdateChannel changes a channel.
func (s *Service) UpdateChannel(ctx context.Context, p Principal, global bool, id string, req ChannelRequest) (*ChannelView, error) {
	c, err := s.getChannel(ctx, p, global, id)
	if err != nil {
		return nil, err
	}
	if req.Type != "" && req.Type != c.Type {
		return nil, model.Errf(model.CodeValidation, "the type of a channel can't be changed")
	}
	if err := s.applyChannel(ctx, p, c, req, false); err != nil {
		return nil, err
	}
	if err := s.store.UpdateChannel(ctx, c); err != nil {
		return nil, err
	}
	return channelView(c), nil
}

// DeleteChannel removes a channel.
func (s *Service) DeleteChannel(ctx context.Context, p Principal, global bool, id string) error {
	c, err := s.getChannel(ctx, p, global, id)
	if err != nil {
		return err
	}
	if err := s.store.DeleteChannel(ctx, c.UserID, c.ID); err != nil {
		return err
	}
	s.store.Audit(ctx, p.User.ID, "notification_channel.delete", c.ID, nil)
	return nil
}

// TestChannel sends a test message to a channel right away.
func (s *Service) TestChannel(ctx context.Context, p Principal, global bool, id string) (*ChannelView, error) {
	c, err := s.getChannel(ctx, p, global, id)
	if err != nil {
		return nil, err
	}
	s.refreshNotifySettings(ctx)
	if err := s.acc.notifier.SendTest(ctx, c); err != nil {
		return nil, model.Errf(model.CodeValidation, "test failed: %v", err)
	}
	c, err = s.store.GetChannelByID(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	return channelView(c), nil
}
