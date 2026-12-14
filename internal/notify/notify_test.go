package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/finn-freitag/tossbox/internal/store"
)

type fakeStore struct {
	mu       sync.Mutex
	chans    []*store.NotificationChannel
	recorded map[string]string
}

func (f *fakeStore) ListEnabledChannels(_ context.Context, ids []string, global bool) ([]*store.NotificationChannel, error) {
	var out []*store.NotificationChannel
	for _, c := range f.chans {
		if !c.Enabled {
			continue
		}
		if c.UserID == "" && global {
			out = append(out, c)
		}
		for _, id := range ids {
			if c.UserID == id {
				out = append(out, c)
			}
		}
	}
	return out, nil
}

func (f *fakeStore) RecordDelivery(_ context.Context, id, msg string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recorded == nil {
		f.recorded = map[string]string{}
	}
	f.recorded[id] = msg
	return nil
}

type fakeSender struct {
	mu    sync.Mutex
	fails int // fail this many times first
	got   []Message
	chans []Channel
}

func (s *fakeSender) Send(_ context.Context, ch Channel, m Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fails > 0 {
		s.fails--
		return errors.New("boom")
	}
	s.got = append(s.got, m)
	s.chans = append(s.chans, ch)
	return nil
}

func (s *fakeSender) messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.got...)
}

type fakeLinks struct{}

func (fakeLinks) DeviceURL(id string) string { return "https://tb.example/devices/" + id }
func (fakeLinks) ExtendURLs(id, user string, _ time.Time) (string, string) {
	return "https://tb.example/action/extend?t=" + id + user, "https://tb.example/action/extend?t=" + id + user
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestDispatchFiltersAndRetries(t *testing.T) {
	st := &fakeStore{chans: []*store.NotificationChannel{
		{ID: "c-owner", UserID: "owner", Type: "fake", Events: []string{"device.expiring"}, Enabled: true, SecretEnc: "s3cret"},
		{ID: "c-viewer", UserID: "viewer", Type: "fake", Events: []string{"device.expiring"}, Enabled: true},
		{ID: "c-other-event", UserID: "owner", Type: "fake", Events: []string{"device.ready"}, Enabled: true},
		{ID: "c-disabled", UserID: "owner", Type: "fake", Events: []string{"device.expiring"}, Enabled: false},
		{ID: "c-stranger", UserID: "stranger", Type: "fake", Events: []string{"device.expiring"}, Enabled: true},
		{ID: "c-global", UserID: "", Type: "fake", Events: []string{"device.expiring"}, Enabled: true},
	}}
	snd := &fakeSender{fails: 1}
	n := New(Options{Store: st, Senders: map[string]Sender{"fake": snd}, Links: fakeLinks{}, RetryDelays: []time.Duration{10 * time.Millisecond}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n.Start(ctx)
	exp := time.Now().Add(time.Hour)
	n.Emit(ctx, Event{Type: DeviceExpiring, Title: "x", Device: &DeviceRef{ID: "d1", ExpiresAt: &exp},
		Recipients: []Recipient{{UserID: "owner", CanExtend: true}, {UserID: "viewer"}}})
	waitFor(t, "3 deliveries", func() bool { return len(snd.messages()) == 3 })
	time.Sleep(50 * time.Millisecond)
	got := map[string]Message{}
	snd.mu.Lock()
	for i, ch := range snd.chans {
		got[ch.ID] = snd.got[i]
		if ch.ID == "c-owner" && ch.Secret != "s3cret" {
			t.Errorf("secret not decrypted: %q", ch.Secret)
		}
	}
	snd.mu.Unlock()
	if len(got) != 3 || got["c-owner"].ExtendURL == "" || got["c-viewer"].ExtendURL != "" || got["c-global"].ExtendURL != "" {
		t.Fatalf("deliveries: %+v", got)
	}
	if got["c-owner"].DeviceURL != "https://tb.example/devices/d1" {
		t.Fatalf("device url: %q", got["c-owner"].DeviceURL)
	}
}

func TestEmitNeverBlocks(t *testing.T) {
	n := New(Options{Store: &fakeStore{}, QueueSize: 2})
	done := make(chan struct{})
	go func() {
		for range 100 {
			n.Emit(context.Background(), Event{Type: DeviceReady})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Emit blocked on a full queue without workers")
	}
}

func TestFailedDeliveryRecorded(t *testing.T) {
	st := &fakeStore{chans: []*store.NotificationChannel{{ID: "c", UserID: "u", Type: "fake", Events: []string{"device.ready"}, Enabled: true}}}
	snd := &fakeSender{fails: 10}
	n := New(Options{Store: st, Senders: map[string]Sender{"fake": snd}, RetryDelays: []time.Duration{time.Millisecond, time.Millisecond}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n.Start(ctx)
	n.Emit(ctx, Event{Type: DeviceReady, Recipients: []Recipient{{UserID: "u"}}})
	waitFor(t, "failure recorded", func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.recorded["c"] == "boom"
	})
	if snd.fails != 7 {
		t.Fatalf("attempts: want 3, got %d", 10-snd.fails)
	}
}

func TestWebhookSignatureAndPayload(t *testing.T) {
	var gotBody []byte
	var gotHdr http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotHdr = r.Header
	}))
	defer srv.Close()
	wh := NewWebhook(func() bool { return false })
	exp := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	m := Message{ID: "m1", Event: DeviceExpiring, Severity: SeverityWarning, Title: "t", Body: "b", Time: exp,
		Device: &DeviceRef{ID: "d1", Name: "Dev", Hostname: "dev", ExpiresAt: &exp}, DeviceURL: "https://x/devices/d1", ExtendURL: "https://x/action/extend?t=abc"}
	if err := wh.Send(context.Background(), Channel{Config: map[string]string{"url": srv.URL + "/hook"}, Secret: "k"}, m); err != nil {
		t.Fatal(err)
	}
	if gotHdr.Get(SignatureHeader) != Sign("k", gotBody) || !strings.HasPrefix(gotHdr.Get(SignatureHeader), "sha256=") {
		t.Fatalf("signature: %q", gotHdr.Get(SignatureHeader))
	}
	if gotHdr.Get("X-Tossbox-Event") != "device.expiring" {
		t.Fatalf("event header: %v", gotHdr)
	}
	var p map[string]any
	json.Unmarshal(gotBody, &p)
	dev, _ := p["device"].(map[string]any)
	acts, _ := p["actions"].(map[string]any)
	if p["event"] != "device.expiring" || dev["url"] != "https://x/devices/d1" || acts["extend_1h"] != "https://x/action/extend?t=abc" {
		t.Fatalf("payload: %s", gotBody)
	}
	// No secret: no signature header.
	wh.Send(context.Background(), Channel{Config: map[string]string{"url": srv.URL}}, m)
	if gotHdr.Get(SignatureHeader) != "" {
		t.Fatal("signature without secret")
	}
}

func TestWebhookErrorsHideURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/", http.StatusFound)
	}))
	defer srv.Close()
	wh := NewWebhook(func() bool { return false })
	err := wh.Send(context.Background(), Channel{Config: map[string]string{"url": srv.URL + "/secret-token-123"}}, Message{})
	if err == nil || strings.Contains(err.Error(), "secret-token-123") || !strings.Contains(err.Error(), "302") {
		t.Fatalf("redirect must not be followed and the URL not leak: %v", err)
	}
	err = wh.Send(context.Background(), Channel{Config: map[string]string{"url": "http://127.0.0.1:1/secret-token-123"}}, Message{})
	if err == nil || strings.Contains(err.Error(), "secret-token-123") {
		t.Fatalf("connection error leaks URL: %v", err)
	}
}

func TestPrivateTargetsBlocked(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer srv.Close()
	block := true
	wh := NewWebhook(func() bool { return block })
	err := wh.Send(context.Background(), Channel{Config: map[string]string{"url": srv.URL}}, Message{})
	if !errors.Is(err, ErrBlockedAddress) || hit {
		t.Fatalf("loopback must be blocked: %v", err)
	}
	block = false
	if err := wh.Send(context.Background(), Channel{Config: map[string]string{"url": srv.URL}}, Message{}); err != nil || !hit {
		t.Fatalf("loopback allowed without the setting: %v", err)
	}
}

func TestValidateURL(t *testing.T) {
	for _, c := range []struct {
		url   string
		block bool
		ok    bool
	}{
		{"https://hooks.example.com/x", true, true},
		{"http://192.168.1.10:8080/hook", false, true},
		{"http://192.168.1.10:8080/hook", true, false},
		{"http://localhost/hook", true, false},
		{"http://[::1]/hook", true, false},
		{"http://169.254.169.254/latest/meta-data", false, false},
		{"http://[fe80::1]/", false, false},
		{"ftp://example.com/", false, false},
		{"file:///etc/passwd", false, false},
		{"gopher://x", false, false},
		{"https://user:pw@example.com/", false, false},
		{"/relative", false, false},
		{"http://100.100.1.1/", true, false},
	} {
		_, err := ValidateURL(c.url, c.block)
		if (err == nil) != c.ok {
			t.Errorf("ValidateURL(%q, %v) = %v, want ok=%v", c.url, c.block, err, c.ok)
		}
	}
	if !blockedAddr(netip.MustParseAddr("::ffff:169.254.169.254"), false) {
		t.Error("mapped link-local not blocked")
	}
}

func TestNtfyBody(t *testing.T) {
	var got map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		auth = r.Header.Get("Authorization")
	}))
	defer srv.Close()
	n := NewNtfy(func() bool { return false })
	m := Message{Title: "web expires in 59 min", Body: "b", Severity: SeverityWarning, DeviceURL: "https://x/devices/1", ExtendURL: "https://x/action/extend?t=a"}
	if err := n.Send(context.Background(), Channel{Config: map[string]string{"server": srv.URL, "topic": "tb"}, Secret: "tk_1"}, m); err != nil {
		t.Fatal(err)
	}
	acts, _ := got["actions"].([]any)
	if got["topic"] != "tb" || got["click"] != "https://x/devices/1" || got["priority"] != float64(4) || len(acts) != 2 || auth != "Bearer tk_1" {
		t.Fatalf("ntfy message: %v auth=%q", got, auth)
	}
	ext := acts[1].(map[string]any)
	if ext["action"] != "http" || ext["method"] != "POST" || ext["url"] != "https://x/action/extend?t=a" {
		t.Fatalf("extend action: %v", ext)
	}
	if !ValidNtfyTopic("my_topic-1") || ValidNtfyTopic("a/b") || ValidNtfyTopic("") {
		t.Fatal("topic validation")
	}
}

func TestEmailCompose(t *testing.T) {
	e := NewEmail(SMTPConfig{Host: "smtp.example.com", From: "TossBox <tb@example.com>"})
	m := Message{ID: "id1", Title: "evil\r\nBcc: victim@example.com", Body: "hello", Time: time.Now(), ExtendPageURL: "https://x/action/extend?t=a"}
	raw := string(e.compose("me@example.com", m))
	head, _, _ := strings.Cut(raw, "\r\n\r\n")
	if strings.Contains(head, "\r\nBcc:") {
		t.Fatalf("header injection: %q", head)
	}
	if !strings.Contains(raw, "Message-ID: <id1@example.com>") || !strings.Contains(raw, "To: me@example.com") {
		t.Fatalf("headers: %q", head)
	}
	for _, bad := range []string{"a@b.c\r\nBcc: x@y.z", "Name <a@b.c>", "nope", ""} {
		if _, err := ValidEmail(bad); err == nil {
			t.Errorf("ValidEmail(%q) accepted", bad)
		}
	}
	if a, err := ValidEmail(" me@example.com "); err != nil || a != "me@example.com" {
		t.Fatalf("ValidEmail: %q %v", a, err)
	}
}
