package tbcli

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRedirectDropsAuthorization(t *testing.T) {
	cases := map[string]struct {
		from, to string
		keep     bool
	}{
		"same host and scheme": {"https://tb.example/a", "https://tb.example/b", true},
		"https to http":        {"https://tb.example/a", "http://tb.example/b", false},
		"other host":           {"https://tb.example/a", "https://evil.example/b", false},
		"other port":           {"https://tb.example/a", "https://tb.example:8443/b", false},
		"http to https":        {"http://tb.example/a", "https://tb.example/b", true},
	}
	for name, c := range cases {
		first, _ := http.NewRequest("GET", c.from, nil)
		first.Header.Set("Authorization", "Bearer secret")
		next, _ := http.NewRequest("GET", c.to, nil)
		next.Header.Set("Authorization", "Bearer secret")
		if err := dropAuthOnRedirect(next, []*http.Request{first}); err != nil {
			t.Fatal(err)
		}
		if got := next.Header.Get("Authorization") != ""; got != c.keep {
			t.Errorf("%s: authorization kept = %v, want %v", name, got, c.keep)
		}
	}
}

// End to end: a redirect to a second server doesn't carry the token.
func TestClientDoesNotLeakTokenOnRedirect(t *testing.T) {
	var leaked string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization")
		w.Write([]byte(`{}`))
	}))
	defer other.Close()
	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/x", http.StatusFound)
	}))
	defer main.Close()
	c := NewClient(main.URL, "tbt_secret")
	c.do(t.Context(), "GET", "/api/me", nil, nil)
	if leaked != "" {
		t.Fatalf("token sent to the redirect target: %q", leaked)
	}
}
