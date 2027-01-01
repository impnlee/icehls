package main

import (
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strings"
	"time"
)

// maxTrackedListeners limits memory use if a client sends many fake proxy
// headers or user agents. Normal listener counts are far below this value.
const maxTrackedListeners = 4096

const listenerMaxUserAgent = 300

// listenerKey identifies one listener without building a joined string on
// every request.
type listenerKey struct {
	ip string
	ua string
}

// listenerIdentity is the stable key and display data for one listener.
type listenerIdentity struct {
	key     listenerKey
	ip      string
	country string
	ua      string
}

// listenerRecord is the state kept for one active listener. It is guarded by
// Mount.lm. HLS has no connection to close, so it expires after listenerTTL.
// Raw connections are counted and removed when they close.
type listenerRecord struct {
	ip        string
	country   string
	ua        string
	firstSeen time.Time
	lastSeen  time.Time
	hlsLast   time.Time
	raw       int
}

// ListenerSnapshot is one current listener for the admin API and status page.
type ListenerSnapshot struct {
	IP          string    `json:"ip"`
	Country     string    `json:"country,omitempty"`
	Region      string    `json:"region,omitempty"`
	City        string    `json:"city,omitempty"`
	ISP         string    `json:"isp,omitempty"`
	UserAgent   string    `json:"user_agent,omitempty"`
	DurationSec int64     `json:"duration_sec"`
	Via         string    `json:"via,omitempty"`
	FirstSeen   time.Time `json:"-"`
}

// cleanIPHeader returns a valid IP address from one proxy header value.
func cleanIPHeader(s string) string {
	s = strings.TrimSpace(strings.Trim(s, `"`))
	if s == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	if net.ParseIP(s) != nil {
		return s
	}
	return ""
}

// maskIP hides the last address part for the public status page.
func maskIP(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if addr.Is4() {
		b := addr.As4()
		return fmt.Sprintf("%d.%d.%d.x", b[0], b[1], b[2])
	}
	b := addr.As16()
	group := func(i int) uint16 { return uint16(b[i])<<8 | uint16(b[i+1]) }
	return fmt.Sprintf("%x:%x:%x::x", group(0), group(2), group(4))
}

// touchHLS marks one HLS listener as active. The same IP with a different
// user agent is a separate listener, so two devices behind one NAT show up.
func (m *Mount) touchHLS(id listenerIdentity) {
	now := time.Now()
	m.lm.Lock()
	if now.Sub(m.lastPrune) >= listenerPruneEvery {
		m.pruneListenersLocked(now)
	}
	rec, ok := m.listeners[id.key]
	if ok && now.Sub(rec.lastSeen) < listenerTouchEvery &&
		rec.ip == id.ip && rec.country == id.country && rec.ua == id.ua {
		m.lm.Unlock()
		return
	}
	if !ok {
		if len(m.listeners) >= maxTrackedListeners {
			m.lm.Unlock()
			return
		}
		rec = &listenerRecord{ip: id.ip, country: id.country, ua: id.ua, firstSeen: now}
		m.listeners[id.key] = rec
	} else {
		rec.ip, rec.country, rec.ua = id.ip, id.country, id.ua
	}
	rec.lastSeen = now
	rec.hlsLast = now
	if len(m.listeners) > m.peak {
		m.peak = len(m.listeners)
	}
	m.lm.Unlock()
}

// addRaw starts tracking a raw audio connection.
func (m *Mount) addRaw(id listenerIdentity) {
	now := time.Now()
	m.lm.Lock()
	if now.Sub(m.lastPrune) >= listenerPruneEvery {
		m.pruneListenersLocked(now)
	}
	rec, ok := m.listeners[id.key]
	if !ok {
		if len(m.listeners) >= maxTrackedListeners {
			m.lm.Unlock()
			return
		}
		rec = &listenerRecord{ip: id.ip, country: id.country, ua: id.ua, firstSeen: now}
		m.listeners[id.key] = rec
	} else {
		rec.ip, rec.country, rec.ua = id.ip, id.country, id.ua
	}
	rec.raw++
	rec.lastSeen = now
	if len(m.listeners) > m.peak {
		m.peak = len(m.listeners)
	}
	m.lm.Unlock()
}

// touchRaw refreshes a raw connection while it is open.
func (m *Mount) touchRaw(key listenerKey) {
	now := time.Now()
	m.lm.Lock()
	if rec, ok := m.listeners[key]; ok {
		rec.lastSeen = now
	}
	m.lm.Unlock()
}

// removeRaw stops tracking a raw connection. It removes the record at once
// when no HLS listener with the same identity is active.
func (m *Mount) removeRaw(key listenerKey) {
	now := time.Now()
	m.lm.Lock()
	if rec, ok := m.listeners[key]; ok {
		if rec.raw > 0 {
			rec.raw--
		}
		rec.lastSeen = now
		if rec.raw == 0 && (rec.hlsLast.IsZero() || now.Sub(rec.hlsLast) > listenerTTL) {
			delete(m.listeners, key)
		}
	}
	m.lm.Unlock()
}

func (m *Mount) pruneListenersLocked(now time.Time) {
	for key, rec := range m.listeners {
		if rec.raw > 0 {
			continue
		}
		if now.Sub(rec.lastSeen) > listenerTTL {
			delete(m.listeners, key)
		}
	}
	m.lastPrune = now
}

func (m *Mount) listenerDetailsLocked(now time.Time) []ListenerSnapshot {
	if len(m.listeners) == 0 {
		return nil
	}
	out := make([]ListenerSnapshot, 0, len(m.listeners))
	for _, rec := range m.listeners {
		dur := int64(now.Sub(rec.firstSeen).Seconds())
		if dur < 0 {
			dur = 0
		}
		hlsActive := !rec.hlsLast.IsZero() && now.Sub(rec.hlsLast) <= listenerTTL
		via := "HLS"
		if rec.raw > 0 && hlsActive {
			via = "HLS + Raw"
		} else if rec.raw > 0 {
			via = "Raw"
		}
		out = append(out, ListenerSnapshot{
			IP:          rec.ip,
			Country:     rec.country,
			UserAgent:   rec.ua,
			DurationSec: dur,
			Via:         via,
			FirstSeen:   rec.firstSeen,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DurationSec != out[j].DurationSec {
			return out[i].DurationSec > out[j].DurationSec
		}
		return out[i].IP < out[j].IP
	})
	return out
}

func (m *Mount) cleanupListeners(now time.Time) {
	m.lm.Lock()
	m.pruneListenersLocked(now)
	m.lm.Unlock()
}
