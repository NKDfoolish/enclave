package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTrustedProxies(t *testing.T) {
	trusted, err := ParseTrustedProxies("172.16.0.0/12, 127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name       string
		remoteAddr string
		forwarded  []string
		want       string
	}{
		{"direct client keeps its address", "203.0.113.7:5000", nil, "203.0.113.7:5000"},
		{"an untrusted peer cannot claim another address", "203.0.113.7:5000", []string{"198.51.100.1"}, "203.0.113.7:5000"},
		{"the proxy's forwarded client is used", "172.18.0.5:40000", []string{"198.51.100.1"}, "198.51.100.1:0"},
		{"a client-written entry left of the real one is ignored", "172.18.0.5:40000", []string{"1.2.3.4, 198.51.100.1"}, "198.51.100.1:0"},
		{"chained trusted proxies are skipped", "127.0.0.1:40000", []string{"198.51.100.1, 172.18.0.5"}, "198.51.100.1:0"},
		{"several header lines are read as one list", "172.18.0.5:40000", []string{"1.2.3.4", "198.51.100.1"}, "198.51.100.1:0"},
		{"a trusted proxy without the header keeps its own address", "172.18.0.5:40000", nil, "172.18.0.5:40000"},
		{"a malformed entry is not believed", "172.18.0.5:40000", []string{"1.2.3.4, garbage"}, "172.18.0.5:40000"},
		{"IPv4-mapped IPv6 peers are matched", "[::ffff:127.0.0.1]:40000", []string{"198.51.100.1"}, "198.51.100.1:0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			handler := TrustedProxies(trusted)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got = r.RemoteAddr
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tt.remoteAddr
			for _, value := range tt.forwarded {
				req.Header.Add("X-Forwarded-For", value)
			}
			handler.ServeHTTP(httptest.NewRecorder(), req)
			if got != tt.want {
				t.Fatalf("RemoteAddr = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseTrustedProxies(t *testing.T) {
	if prefixes, err := ParseTrustedProxies(""); err != nil || prefixes != nil {
		t.Fatalf("empty list = %v, %v; want none", prefixes, err)
	}
	for _, bad := range []string{"not-an-ip", "10.0.0.0/33"} {
		if _, err := ParseTrustedProxies(bad); err == nil {
			t.Fatalf("ParseTrustedProxies(%q) succeeded, want an error", bad)
		}
	}
}
