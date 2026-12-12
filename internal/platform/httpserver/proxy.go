package httpserver

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ParseTrustedProxies parses a comma-separated list of CIDR prefixes or single addresses
// ("10.0.0.0/8, 127.0.0.1"), as read from configuration. Empty input means no proxy is trusted.
func ParseTrustedProxies(list string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, item := range strings.Split(list, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if !strings.Contains(item, "/") {
			addr, err := netip.ParseAddr(item)
			if err != nil {
				return nil, fmt.Errorf("trusted proxy %q: %w", item, err)
			}
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		prefix, err := netip.ParsePrefix(item)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q: %w", item, err)
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes, nil
}

// TrustedProxies replaces r.RemoteAddr with the client's address taken from X-Forwarded-For,
// but only when the connection comes from one of the trusted proxies. Anyone can send an
// X-Forwarded-For header, so the header from any other peer is ignored. Each proxy appends the
// address it received the request from, so the client is the right-most entry that is not a
// trusted proxy itself; entries further left were written by the client and are not believed.
func TrustedProxies(trusted []netip.Prefix) Middleware {
	return func(next http.Handler) http.Handler {
		if len(trusted) == 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			peer, ok := addrOf(r.RemoteAddr)
			if !ok || !isTrusted(peer, trusted) {
				next.ServeHTTP(w, r)
				return
			}
			client, found := forwardedClient(r.Header.Values("X-Forwarded-For"), trusted)
			if !found {
				next.ServeHTTP(w, r)
				return
			}
			forwarded := *r
			forwarded.RemoteAddr = net.JoinHostPort(client.String(), "0")
			next.ServeHTTP(w, &forwarded)
		})
	}
}

// forwardedClient returns the right-most address in the X-Forwarded-For values that is not a
// trusted proxy, or the left-most one when every entry is trusted.
func forwardedClient(values []string, trusted []netip.Prefix) (netip.Addr, bool) {
	var entries []string
	for _, value := range values {
		entries = append(entries, strings.Split(value, ",")...)
	}
	var client netip.Addr
	for i := len(entries) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(strings.TrimSpace(entries[i]))
		if err != nil {
			// A malformed entry: stop, rather than believe anything to its left.
			break
		}
		client = addr.Unmap()
		if !isTrusted(client, trusted) {
			return client, true
		}
	}
	return client, client.IsValid()
}

// addrOf returns the IP address of a "host:port" remote address.
func addrOf(remoteAddr string) (netip.Addr, bool) {
	addrPort, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	return addrPort.Addr().Unmap(), true
}

// isTrusted reports whether addr is inside one of the trusted prefixes.
func isTrusted(addr netip.Addr, trusted []netip.Prefix) bool {
	for _, prefix := range trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}
