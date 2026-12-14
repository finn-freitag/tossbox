package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const userAgent = "TossBox-Notifier/1"

// ---------------------------------------------------------------- webhook

// WebhookPayload is the JSON body POSTed to webhooks (docs/API.md).
type WebhookPayload struct {
	ID       string            `json:"id"`
	Event    EventType         `json:"event"`
	Severity string            `json:"severity"`
	Title    string            `json:"title"`
	Message  string            `json:"message"`
	Time     time.Time         `json:"time"`
	Device   *webhookDevice    `json:"device,omitempty"`
	Node     *NodeRef          `json:"node,omitempty"`
	Actions  map[string]string `json:"actions,omitempty"`
	Data     map[string]string `json:"data,omitempty"`
}

type webhookDevice struct {
	DeviceRef
	URL string `json:"url,omitempty"`
}

// SignatureHeader carries "sha256=" + hex HMAC-SHA256(secret, body).
const SignatureHeader = "X-Tossbox-Signature"

// Sign returns the signature header value of a body.
func Sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// Webhook POSTs JSON.
type Webhook struct{ Client *http.Client }

// NewWebhook creates the webhook sender.
func NewWebhook(blockPrivate func() bool) *Webhook {
	return &Webhook{Client: newHTTPClient(blockPrivate, 15*time.Second)}
}

// Send implements Sender.
func (w *Webhook) Send(ctx context.Context, ch Channel, m Message) error {
	p := WebhookPayload{ID: m.ID, Event: m.Event, Severity: m.Severity, Title: m.Title, Message: m.Body, Time: m.Time, Node: m.Node, Data: m.Data}
	if m.Device != nil {
		p.Device = &webhookDevice{DeviceRef: *m.Device, URL: m.DeviceURL}
	}
	if m.ExtendURL != "" {
		p.Actions = map[string]string{"extend_1h": m.ExtendURL}
	}
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ch.Config["url"], bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("X-Tossbox-Event", string(m.Event))
	req.Header.Set("X-Tossbox-Delivery", m.ID)
	if ch.Secret != "" {
		req.Header.Set(SignatureHeader, Sign(ch.Secret, body))
	}
	return doRequest(w.Client, req)
}

func doRequest(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return cleanErr(err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("server answered HTTP %d", resp.StatusCode)
	}
	return nil
}

// ---------------------------------------------------------------- ntfy

// DefaultNtfyServer is used when a channel has no server.
const DefaultNtfyServer = "https://ntfy.sh"

var ntfyTopic = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidNtfyTopic reports whether a topic name is valid.
func ValidNtfyTopic(t string) bool { return ntfyTopic.MatchString(t) }

// Ntfy publishes to an ntfy server with its JSON API.
type Ntfy struct{ Client *http.Client }

// NewNtfy creates the ntfy sender.
func NewNtfy(blockPrivate func() bool) *Ntfy {
	return &Ntfy{Client: newHTTPClient(blockPrivate, 15*time.Second)}
}

type ntfyAction struct {
	Action string `json:"action"`
	Label  string `json:"label"`
	URL    string `json:"url"`
	Method string `json:"method,omitempty"`
	Clear  bool   `json:"clear,omitempty"`
}

type ntfyMessage struct {
	Topic    string       `json:"topic"`
	Title    string       `json:"title"`
	Message  string       `json:"message"`
	Priority int          `json:"priority,omitempty"`
	Tags     []string     `json:"tags,omitempty"`
	Click    string       `json:"click,omitempty"`
	Actions  []ntfyAction `json:"actions,omitempty"`
}

// ntfyBody builds the JSON message.
func ntfyBody(topic string, m Message) ntfyMessage {
	nm := ntfyMessage{Topic: topic, Title: m.Title, Message: m.Body, Priority: 3, Click: m.DeviceURL}
	switch m.Severity {
	case SeverityWarning:
		nm.Priority, nm.Tags = 4, []string{"warning"}
	case SeverityError:
		nm.Priority, nm.Tags = 4, []string{"rotating_light"}
	default:
		nm.Tags = []string{"white_check_mark"}
	}
	if m.DeviceURL != "" {
		nm.Actions = append(nm.Actions, ntfyAction{Action: "view", Label: "Open", URL: m.DeviceURL})
	}
	if m.ExtendURL != "" {
		// An http action: ntfy POSTs the signed link, no login needed.
		nm.Actions = append(nm.Actions, ntfyAction{Action: "http", Label: "Extend 1h", URL: m.ExtendURL, Method: "POST", Clear: true})
	}
	return nm
}

// Send implements Sender.
func (n *Ntfy) Send(ctx context.Context, ch Channel, m Message) error {
	server := strings.TrimRight(ch.Config["server"], "/")
	if server == "" {
		server = DefaultNtfyServer
	}
	body, err := json.Marshal(ntfyBody(ch.Config["topic"], m))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server+"/", bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid server URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if ch.Secret != "" {
		req.Header.Set("Authorization", "Bearer "+ch.Secret)
	}
	return doRequest(n.Client, req)
}

// ---------------------------------------------------------------- email

// SMTPConfig is the global mail server configuration.
type SMTPConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	// TLS: starttls (default, required), tls (implicit TLS, port 465) or
	// none (plain text, only for local relays).
	TLS string
}

// Enabled reports whether email can be sent.
func (c SMTPConfig) Enabled() bool { return c.Host != "" && c.From != "" }

// Email sends plain-text mails over SMTP.
type Email struct {
	Cfg SMTPConfig
	// dial is replaceable in tests.
	dial func(ctx context.Context, addr string) (net.Conn, error)
}

// NewEmail creates the email sender.
func NewEmail(cfg SMTPConfig) *Email {
	return &Email{Cfg: cfg, dial: func(ctx context.Context, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}}
}

// ValidEmail returns the normalized address or an error.
func ValidEmail(s string) (string, error) {
	s = strings.TrimSpace(s)
	a, err := mail.ParseAddress(s)
	if err != nil || a.Name != "" || a.Address != s || strings.ContainsAny(s, "\r\n<>") || len(s) > 254 {
		return "", errors.New("invalid email address")
	}
	return a.Address, nil
}

func headerSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return ' '
		}
		return r
	}, s)
}

// compose renders the mail.
func (e *Email) compose(to string, m Message) []byte {
	var b strings.Builder
	b.WriteString(m.Body)
	b.WriteString("\n")
	if m.Device != nil {
		fmt.Fprintf(&b, "\nDevice: %s (%s)\n", m.Device.Name, m.Device.Hostname)
		if m.Device.ExpiresAt != nil {
			fmt.Fprintf(&b, "Expires: %s\n", m.Device.ExpiresAt.UTC().Format("2006-01-02 15:04 MST"))
		}
	}
	if m.Node != nil {
		fmt.Fprintf(&b, "\nNode: %s\n", m.Node.Name)
	}
	if m.DeviceURL != "" {
		fmt.Fprintf(&b, "\nOpen the device: %s\n", m.DeviceURL)
	}
	if m.ExtendPageURL != "" {
		fmt.Fprintf(&b, "Extend it by one hour: %s\n(The link opens a confirmation page; it works once and only until the device expires.)\n", m.ExtendPageURL)
	}
	b.WriteString("\n-- \nTossBox notifications. Change them in the dashboard under Profile > Notifications.\n")

	var msg bytes.Buffer
	hdr := func(k, v string) { fmt.Fprintf(&msg, "%s: %s\r\n", k, v) }
	hdr("From", headerSafe(e.Cfg.From))
	hdr("To", headerSafe(to))
	hdr("Subject", mime.QEncoding.Encode("utf-8", headerSafe("[TossBox] "+m.Title)))
	hdr("Date", m.Time.Format(time.RFC1123Z))
	host := "tossbox"
	if a, err := mail.ParseAddress(e.Cfg.From); err == nil {
		if _, h, ok := strings.Cut(a.Address, "@"); ok {
			host = h
		}
	}
	hdr("Message-ID", "<"+m.ID+"@"+headerSafe(host)+">")
	hdr("MIME-Version", "1.0")
	hdr("Content-Type", "text/plain; charset=utf-8")
	hdr("Content-Transfer-Encoding", "quoted-printable")
	hdr("Auto-Submitted", "auto-generated")
	msg.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&msg)
	qp.Write([]byte(strings.ReplaceAll(b.String(), "\n", "\r\n")))
	qp.Close()
	return msg.Bytes()
}

// Send implements Sender.
func (e *Email) Send(ctx context.Context, ch Channel, m Message) error {
	if !e.Cfg.Enabled() {
		return errors.New("email is not configured on this server")
	}
	to, err := ValidEmail(ch.Config["address"])
	if err != nil {
		return err
	}
	from := e.Cfg.From
	if a, err := mail.ParseAddress(from); err == nil {
		from = a.Address
	}
	port := e.Cfg.Port
	if port == 0 {
		port = 587
		if e.Cfg.TLS == "tls" {
			port = 465
		}
	}
	addr := net.JoinHostPort(e.Cfg.Host, strconv.Itoa(port))
	conn, err := e.dial(ctx, addr)
	if err != nil {
		return cleanErr(err)
	}
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	tlsCfg := &tls.Config{ServerName: e.Cfg.Host, MinVersion: tls.VersionTLS12}
	if e.Cfg.TLS == "tls" {
		tc := tls.Client(conn, tlsCfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			conn.Close()
			return fmt.Errorf("TLS: %v", err)
		}
		conn = tc
	}
	c, err := smtp.NewClient(conn, e.Cfg.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("SMTP: %v", err)
	}
	defer c.Close()
	if e.Cfg.TLS == "" || e.Cfg.TLS == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("SMTP server doesn't offer STARTTLS")
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("STARTTLS: %v", err)
		}
	}
	if e.Cfg.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", e.Cfg.Username, e.Cfg.Password, e.Cfg.Host)); err != nil {
			return errors.New("SMTP authentication failed")
		}
	}
	if err := c.Mail(from); err != nil {
		return fmt.Errorf("SMTP MAIL FROM: %v", err)
	}
	if err := c.Rcpt(to); err != nil {
		return fmt.Errorf("SMTP RCPT TO: %v", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA: %v", err)
	}
	if _, err := w.Write(e.compose(to, m)); err != nil {
		return fmt.Errorf("SMTP: %v", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("SMTP: %v", err)
	}
	return c.Quit()
}
