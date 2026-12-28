package main

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// builtinProxyPrefixes are always trusted without configuration: Cloudflare's
// published edge ranges (https://www.cloudflare.com/ips-v4 and
// https://www.cloudflare.com/ips-v6) and loopback. Loopback lets a local
// tunnel such as cloudflared report the real listener IP and country.
var builtinProxyPrefixes = mustParsePrefixes([]string{
	"173.245.48.0/20",
	"103.21.244.0/22",
	"103.22.200.0/22",
	"103.31.4.0/22",
	"141.101.64.0/18",
	"108.162.192.0/18",
	"190.93.240.0/20",
	"188.114.96.0/20",
	"197.234.240.0/22",
	"198.41.128.0/17",
	"162.158.0.0/15",
	"104.16.0.0/13",
	"104.24.0.0/14",
	"172.64.0.0/13",
	"131.0.72.0/22",
	"2400:cb00::/32",
	"2606:4700::/32",
	"2803:f800::/32",
	"2405:b500::/32",
	"2405:8100::/32",
	"2a06:98c0::/29",
	"2c0f:f248::/32",
	"127.0.0.0/8",
	"::1/128",
})

func mustParsePrefixes(list []string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		p, err := parseProxyPrefix(s)
		if err != nil {
			panic(err)
		}
		out = append(out, p)
	}
	return out
}

// parseProxyPrefix accepts a single IP address or a CIDR range.
func parseProxyPrefix(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	if a.Is4In6() {
		a = a.Unmap()
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

// trustedProxySet keeps IPv4 and IPv6 prefixes apart so a lookup checks only
// the address family of the peer.
type trustedProxySet struct {
	v4 []netip.Prefix
	v6 []netip.Prefix
}

func addProxyPrefix(set *trustedProxySet, p netip.Prefix) {
	if p.Addr().Is4() {
		set.v4 = append(set.v4, p)
	} else {
		set.v6 = append(set.v6, p)
	}
}

func compileTrustedProxies(extra []string) *trustedProxySet {
	set := &trustedProxySet{
		v4: make([]netip.Prefix, 0, len(builtinProxyPrefixes)+len(extra)),
		v6: make([]netip.Prefix, 0, len(builtinProxyPrefixes)+len(extra)),
	}
	for _, p := range builtinProxyPrefixes {
		addProxyPrefix(set, p)
	}
	for _, s := range extra {
		if p, err := parseProxyPrefix(s); err == nil {
			addProxyPrefix(set, p)
		}
	}
	return set
}

func (s *Server) setTrustedProxies(extra []string) {
	s.trusted.Store(compileTrustedProxies(extra))
}

func (s *Server) isTrustedIP(ip string) bool {
	set := s.trusted.Load()
	if set == nil {
		return false
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if addr.Is4() {
		for _, p := range set.v4 {
			if p.Contains(addr) {
				return true
			}
		}
		return false
	}
	for _, p := range set.v6 {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func peerIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return strings.Trim(remoteAddr, "[]")
	}
	return host
}

// resolveClientIP returns the listener address and whether the request came
// from Cloudflare, loopback, or a configured trusted proxy. Forwarding headers
// are used only for those peers. Other clients use their direct connection
// address, so they cannot fake their IP or country.
func (s *Server) resolveClientIP(r *http.Request) (ip string, trusted bool) {
	peer := peerIP(r.RemoteAddr)
	if !s.isTrustedIP(peer) {
		return peer, false
	}
	if ip := cleanIPHeader(r.Header.Get("CF-Connecting-IP")); ip != "" {
		return ip, true
	}
	if ip := cleanIPHeader(r.Header.Get("X-Real-IP")); ip != "" {
		return ip, true
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		// Read from the right and skip trusted proxies, so a client cannot
		// prepend a fake address to the chain.
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			ip := cleanIPHeader(parts[i])
			if ip == "" || s.isTrustedIP(ip) {
				continue
			}
			return ip, true
		}
	}
	return peer, true
}

func (s *Server) clientIP(r *http.Request) string {
	ip, _ := s.resolveClientIP(r)
	return ip
}

// countryFromRequest returns the CF-IPCountry code for a request from
// Cloudflare, loopback, or a configured trusted proxy.
func countryFromRequest(r *http.Request, trusted bool) string {
	if !trusted {
		return ""
	}
	code := strings.ToUpper(strings.TrimSpace(r.Header.Get("CF-IPCountry")))
	if len(code) != 2 || code == "XX" {
		return ""
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return ""
		}
	}
	return code
}

func (s *Server) listenerIdentityFromRequest(r *http.Request) listenerIdentity {
	ip, trusted := s.resolveClientIP(r)
	ua := truncateText(r.UserAgent(), listenerMaxUserAgent)
	if ua == "" {
		ua = "Unknown"
	}
	return listenerIdentity{
		key:     listenerKey{ip: ip, ua: ua},
		ip:      ip,
		country: countryFromRequest(r, trusted),
		ua:      ua,
	}
}
