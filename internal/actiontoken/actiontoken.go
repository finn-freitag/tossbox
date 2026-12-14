// Package actiontoken signs and verifies short-lived, single-purpose links
// that let a user act without logging in, e.g. the "Extend 1h" button in a
// notification. A token names one action, one device and one user; it is
// bound to the device's expiry deadline at signing time, so it stops working
// once the device was extended (single use) and when the deadline passes.
package actiontoken

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
)

// ActionExtend extends a device's TTL.
const ActionExtend = "extend"

// MaxLifetime bounds how long a token is valid.
const MaxLifetime = 48 * time.Hour

const version = "a1"

// ErrInvalid is returned for malformed, forged or expired tokens.
var ErrInvalid = errors.New("invalid or expired link")

// Claims are the signed contents of a token.
type Claims struct {
	Action   string
	DeviceID string
	UserID   string
	Hours    int
	// Deadline is the device's expires_at the token was issued for.
	Deadline time.Time
	// Expires is when the token stops working.
	Expires time.Time
}

// Signer signs and verifies tokens.
type Signer struct{ key []byte }

// DeriveKey derives the token key from the dashboard's secret key.
func DeriveKey(master []byte) []byte {
	m := hmac.New(sha256.New, master)
	m.Write([]byte("tossbox/action-token/v1"))
	return m.Sum(nil)
}

// New creates a signer. A nil key gets a random one (tokens then stop
// working when the process restarts).
func New(key []byte) *Signer {
	if len(key) == 0 {
		key = make([]byte, 32)
		rand.Read(key)
	}
	return &Signer{key: key}
}

func (s *Signer) mac(payload string) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(payload))
	return m.Sum(nil)
}

// Sign returns a URL-safe token.
func (s *Signer) Sign(c Claims) string {
	payload := strings.Join([]string{version, c.Action, c.DeviceID, c.UserID, strconv.Itoa(c.Hours),
		strconv.FormatInt(c.Deadline.Unix(), 10), strconv.FormatInt(c.Expires.Unix(), 10)}, "|")
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(s.mac(payload))
}

// Verify checks a token for an action and returns its claims.
func (s *Signer) Verify(tok, action string, now time.Time) (Claims, error) {
	if len(tok) > 1024 {
		return Claims{}, ErrInvalid
	}
	p64, m64, ok := strings.Cut(tok, ".")
	if !ok {
		return Claims{}, ErrInvalid
	}
	raw, err1 := base64.RawURLEncoding.DecodeString(p64)
	mac, err2 := base64.RawURLEncoding.DecodeString(m64)
	if err1 != nil || err2 != nil || !hmac.Equal(mac, s.mac(string(raw))) {
		return Claims{}, ErrInvalid
	}
	f := strings.Split(string(raw), "|")
	if len(f) != 7 || f[0] != version || f[1] != action {
		return Claims{}, ErrInvalid
	}
	hours, err1 := strconv.Atoi(f[4])
	dl, err2 := strconv.ParseInt(f[5], 10, 64)
	exp, err3 := strconv.ParseInt(f[6], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return Claims{}, ErrInvalid
	}
	c := Claims{Action: f[1], DeviceID: f[2], UserID: f[3], Hours: hours, Deadline: time.Unix(dl, 0).UTC(), Expires: time.Unix(exp, 0).UTC()}
	if !now.Before(c.Expires) {
		return Claims{}, ErrInvalid
	}
	return c, nil
}
