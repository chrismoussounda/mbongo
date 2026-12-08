package pawapay

import (
	"net/url"
	"testing"
)

func TestAuthority(t *testing.T) {
	for in, want := range map[string]string{
		"https://Acme.example:443/cb":  "acme.example",
		"http://acme.example:80/cb":    "acme.example",
		"https://acme.example:8443/cb": "acme.example:8443",
		"http://127.0.0.1:9000/cb":     "127.0.0.1:9000",
		"http://[::1]:9000/cb":         "[::1]:9000",
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := authority(u); got != want {
			t.Errorf("authority(%s) = %s, want %s", in, got, want)
		}
	}
}
