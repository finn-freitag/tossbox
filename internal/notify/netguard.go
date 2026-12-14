package notify

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Webhook and ntfy URLs are user input, so delivering to them is a
// server-side request on the user's behalf (SSRF). Mitigations:
//   - only http and https URLs without credentials;
//   - link-local (cloud metadata), multicast and unspecified addresses are
//     always refused, checked on the resolved address at connect time (no
//     DNS rebinding);
//   - with the admin setting notify_block_private_targets, loopback and
//     private ranges (RFC 1918, ULA, CGNAT) are refused as well;
//   - redirects are not followed, response bodies are not shown to users and
//     environment proxies are not used.

// ErrBlockedAddress is returned for refused target addresses.
var ErrBlockedAddress = errors.New("target address is not allowed")

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// blockedAddr reports whether connecting to a is refused.
func blockedAddr(a netip.Addr, blockPrivate bool) bool {
	a = a.Unmap()
	if a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsMulticast() || a.IsUnspecified() || a.IsInterfaceLocalMulticast() {
		return true
	}
	if blockPrivate && (a.IsLoopback() || a.IsPrivate() || cgnat.Contains(a)) {
		return true
	}
	return false
}

// ValidateURL checks a webhook / ntfy server URL.
func ValidateURL(raw string, blockPrivate bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, errors.New("must be an absolute http(s) URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("only http and https URLs are allowed")
	}
	if u.User != nil {
		return nil, errors.New("credentials in the URL are not allowed (use the secret / token field)")
	}
	if len(raw) > 2048 {
		return nil, errors.New("URL is too long")
	}
	if a, err := netip.ParseAddr(strings.Trim(u.Hostname(), "[]")); err == nil && blockedAddr(a, blockPrivate) {
		return nil, ErrBlockedAddress
	}
	if blockPrivate && strings.EqualFold(u.Hostname(), "localhost") {
		return nil, ErrBlockedAddress
	}
	return u, nil
}

// newHTTPClient returns a client that refuses blocked addresses at connect
// time and doesn't follow redirects.
func newHTTPClient(blockPrivate func() bool, timeout time.Duration) *http.Client {
	d := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			a, err := netip.ParseAddr(host)
			if err != nil {
				return ErrBlockedAddress
			}
			if blockedAddr(a, blockPrivate != nil && blockPrivate()) {
				return ErrBlockedAddress
			}
			return nil
		},
	}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           d.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          10,
		IdleConnTimeout:       60 * time.Second,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// cleanErr removes URLs (which may carry tokens) from transport errors.
func cleanErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrBlockedAddress) {
		return ErrBlockedAddress
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("timed out")
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Err != nil {
		return fmt.Errorf("connection failed: %v", oe.Err)
	}
	var de *net.DNSError
	if errors.As(err, &de) {
		return fmt.Errorf("DNS lookup failed: %s", de.Err)
	}
	return err
}
