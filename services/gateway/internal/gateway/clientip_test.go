package gateway

import (
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestClientIP(t *testing.T) {
	ingress := []netip.Prefix{netip.MustParsePrefix("10.42.0.0/16")}
	for _, tc := range []struct {
		name    string
		trusted []netip.Prefix
		peer    string
		xff     []string
		want    string
	}{
		{"nothing trusted: header ignored", nil, "10.42.0.5:1", []string{"198.51.100.1"}, "10.42.0.5"},
		{"forged by a direct caller", ingress, "203.0.113.7:1", []string{"198.51.100.1"}, "203.0.113.7"},
		{"through the ingress", ingress, "10.42.0.5:1", []string{"203.0.113.7"}, "203.0.113.7"},
		{"forged, then appended by the ingress", ingress, "10.42.0.5:1", []string{"198.51.100.1, 203.0.113.7"}, "203.0.113.7"},
		{"forged in a separate header line", ingress, "10.42.0.5:1", []string{"198.51.100.1", "203.0.113.7"}, "203.0.113.7"},
		{"two trusted hops", ingress, "10.42.0.5:1", []string{"203.0.113.7, 10.42.1.1"}, "203.0.113.7"},
		{"no header", ingress, "10.42.0.5:1", nil, "10.42.0.5"},
		{"garbage", ingress, "10.42.0.5:1", []string{"203.0.113.7, nonsense"}, "10.42.0.5"},
		{"IPv6 client", ingress, "10.42.0.5:1", []string{"2001:db8::1"}, "2001:db8::1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tc.peer
			for _, v := range tc.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			g := &gw{cfg: Config{TrustedProxies: tc.trusted}}
			if got := g.clientIP(r); got != tc.want {
				t.Errorf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
}
