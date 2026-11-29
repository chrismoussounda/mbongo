package portal

import (
	"net/http/httptest"
	"testing"
)

func TestClientIPTrustsOnlyTheAddressTheProxyAdded(t *testing.T) {
	for _, c := range []struct{ remote, forwarded, want string }{
		{"203.0.113.9:5000", "198.51.100.1", "203.0.113.9"},
		{"172.18.0.5:5000", "", "172.18.0.5"},
		{"172.18.0.5:5000", "6.6.6.6, 198.51.100.1", "198.51.100.1"},
		{"127.0.0.1:5000", "198.51.100.1:4431", "198.51.100.1"},
		{"127.0.0.1:5000", "2001:db8::1", "2001:db8::1"},
		{"127.0.0.1:5000", "[2001:db8::1]:443", "2001:db8::1"},
		{"127.0.0.1:5000", "not-an-ip", "127.0.0.1"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.forwarded != "" {
			r.Header.Set("X-Forwarded-For", c.forwarded)
		}
		if got := clientIP(r); got != c.want {
			t.Errorf("%s via %q: %s, want %s", c.remote, c.forwarded, got, c.want)
		}
	}
}
