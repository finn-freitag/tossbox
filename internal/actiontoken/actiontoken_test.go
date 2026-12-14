package actiontoken

import (
	"strings"
	"testing"
	"time"
)

func TestSignVerify(t *testing.T) {
	s := New(DeriveKey([]byte("0123456789abcdef0123456789abcdef")))
	now := time.Unix(1_800_000_000, 0)
	c := Claims{Action: ActionExtend, DeviceID: "d1", UserID: "u1", Hours: 1, Deadline: now.Add(time.Hour), Expires: now.Add(time.Hour)}
	tok := s.Sign(c)
	got, err := s.Verify(tok, ActionExtend, now)
	if err != nil || got.DeviceID != "d1" || got.UserID != "u1" || got.Hours != 1 || !got.Deadline.Equal(c.Deadline) {
		t.Fatalf("verify: %+v %v", got, err)
	}
	if _, err := s.Verify(tok, "delete", now); err == nil {
		t.Fatal("other action accepted")
	}
	if _, err := s.Verify(tok, ActionExtend, now.Add(time.Hour)); err == nil {
		t.Fatal("expired token accepted")
	}
	if _, err := New([]byte("other key")).Verify(tok, ActionExtend, now); err == nil {
		t.Fatal("token of another key accepted")
	}
	// Tampering with the payload breaks the MAC.
	p, m, _ := strings.Cut(tok, ".")
	forged := New(DeriveKey([]byte("x"))).Sign(Claims{Action: ActionExtend, DeviceID: "d2", UserID: "u1", Hours: 100, Deadline: c.Deadline, Expires: c.Expires})
	fp, _, _ := strings.Cut(forged, ".")
	if _, err := s.Verify(fp+"."+m, ActionExtend, now); err == nil {
		t.Fatal("forged payload accepted")
	}
	for _, bad := range []string{"", ".", p, p + ".", "a.b.c", strings.Repeat("a", 2000)} {
		if _, err := s.Verify(bad, ActionExtend, now); err == nil {
			t.Fatalf("malformed token %q accepted", bad)
		}
	}
}
