package api

import "testing"

func TestSafeRedirect(t *testing.T) {
	for in, want := range map[string]string{
		"": "/", "//evil.example": "/", "https://evil.example": "/", "/\\evil.example": "/", "/api/auth/logout": "/",
		"/\t/evil.example": "/", "/\n/evil.example": "/", "/\x00/x": "/", "/\x7f/x": "/", "/\v/evil.example": "/",
		"/%2f/evil.example": "/", "/a\\b": "/", "/ok\\": "/", "///evil.example": "/", "/api/x": "/",
		"evil.example": "/", "http://evil.example/": "/", "javascript:alert(1)": "/", "/%09/x": "/%09/x",
		"/devices": "/devices", "/devices/1?x=y": "/devices/1?x=y", "/a\r\nSet-Cookie: x": "/",
	} {
		if got := safeRedirect(in); got != want {
			t.Errorf("safeRedirect(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClaims(t *testing.T) {
	if !claimBool(true) || !claimBool("true") || claimBool("yes") || claimBool(nil) {
		t.Fatal("claimBool")
	}
	if g := claimStrings([]any{"a", 1, "b"}); len(g) != 2 || g[1] != "b" {
		t.Fatalf("claimStrings: %v", g)
	}
	if g := claimStrings("solo"); len(g) != 1 {
		t.Fatalf("claimStrings string: %v", g)
	}
}
