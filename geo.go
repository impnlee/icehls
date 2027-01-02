package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	defaultGeoAPI    = "https://ipwho.is"
	geoLookupTimeout = 5 * time.Second
	geoCacheTTL      = 24 * time.Hour
	geoErrorTTL      = 10 * time.Minute
	geoMaxCache      = 4096
	geoMaxResponse   = 64 << 10
	geoQueueSize     = 256
)

// geoInfo is the location and network data for one listener, shown only on
// the admin page.
type geoInfo struct {
	country string
	region  string
	city    string
	isp     string
}

type geoCacheEntry struct {
	info      geoInfo
	expiresAt time.Time
}

// geoResolver looks up listener IP addresses in the background and keeps a
// small cache, so status requests never wait for the lookup service.
type geoResolver struct {
	log    *log.Logger
	client *http.Client
	base   string

	mu      sync.Mutex
	cache   map[string]geoCacheEntry
	pending map[string]bool
	queue   chan string
}

// geoAPIBase returns the IP lookup base URL. IMPNLEE_GEO_API can point it at a
// mirror or a test server.
func geoAPIBase() string {
	if b := strings.TrimRight(strings.TrimSpace(os.Getenv("IMPNLEE_GEO_API")), "/"); b != "" {
		return b
	}
	return defaultGeoAPI
}

func newGeoResolver(l *log.Logger) *geoResolver {
	g := &geoResolver{
		log:     l,
		client:  &http.Client{Timeout: geoLookupTimeout},
		base:    geoAPIBase(),
		cache:   make(map[string]geoCacheEntry),
		pending: make(map[string]bool),
		queue:   make(chan string, geoQueueSize),
	}
	go g.worker()
	return g
}

// isPublicAddr reports whether an IP address can be looked up. Private,
// loopback, link-local and other special ranges are skipped.
func isPublicAddr(a netip.Addr) bool {
	if !a.IsValid() {
		return false
	}
	a = a.Unmap()
	if a.IsUnspecified() || a.IsLoopback() || a.IsPrivate() ||
		a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsMulticast() {
		return false
	}
	if a.Is4() {
		b := a.As4()
		// Carrier-grade NAT (100.64.0.0/10) is not a public address.
		if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
			return false
		}
	}
	return a.IsGlobalUnicast()
}

// lookup returns cached data for ip. On a cache miss it queues a background
// lookup and returns empty data at once.
func (g *geoResolver) lookup(ip string) geoInfo {
	if g == nil {
		return geoInfo{}
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil || !isPublicAddr(addr) {
		return geoInfo{}
	}
	key := addr.Unmap().String()
	now := time.Now()

	g.mu.Lock()
	if e, ok := g.cache[key]; ok && now.Before(e.expiresAt) {
		info := e.info
		g.mu.Unlock()
		return info
	}
	if !g.pending[key] {
		select {
		case g.queue <- key:
			g.pending[key] = true
		default:
			// The queue is full. The next admin refresh tries again.
		}
	}
	g.mu.Unlock()
	return geoInfo{}
}

func (g *geoResolver) worker() {
	for ip := range g.queue {
		info := g.fetch(ip)
		ttl := geoCacheTTL
		if info.country == "" && info.region == "" && info.city == "" && info.isp == "" {
			ttl = geoErrorTTL
		}
		g.store(ip, info, ttl)
		g.mu.Lock()
		delete(g.pending, ip)
		g.mu.Unlock()
	}
}

type geoAPIResponse struct {
	Success     bool   `json:"success"`
	CountryCode string `json:"country_code"`
	Region      string `json:"region"`
	City        string `json:"city"`
	Connection  struct {
		ISP string `json:"isp"`
		Org string `json:"org"`
	} `json:"connection"`
}

func cleanCountryCode(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if len(s) != 2 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'A' || s[i] > 'Z' {
			return ""
		}
	}
	return s
}

func (g *geoResolver) fetch(ip string) geoInfo {
	req, err := http.NewRequest(http.MethodGet, g.base+"/"+ip, nil)
	if err != nil {
		return geoInfo{}
	}
	req.Header.Set("User-Agent", "impnlee Streaming Server/"+appVersion)
	req.Header.Set("Accept", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		g.log.Printf("geo lookup %s: %v", ip, err)
		return geoInfo{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return geoInfo{}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, geoMaxResponse+1))
	if err != nil || len(body) > geoMaxResponse {
		return geoInfo{}
	}
	var r geoAPIResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return geoInfo{}
	}
	if !r.Success {
		return geoInfo{}
	}
	isp := strings.TrimSpace(r.Connection.ISP)
	if isp == "" {
		isp = strings.TrimSpace(r.Connection.Org)
	}
	return geoInfo{
		country: cleanCountryCode(r.CountryCode),
		region:  truncateText(r.Region, 80),
		city:    truncateText(r.City, 80),
		isp:     truncateText(isp, 120),
	}
}

func (g *geoResolver) store(ip string, info geoInfo, ttl time.Duration) {
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, exists := g.cache[ip]; !exists && len(g.cache) >= geoMaxCache {
		for k, e := range g.cache {
			if now.After(e.expiresAt) {
				delete(g.cache, k)
			}
		}
		for len(g.cache) >= geoMaxCache {
			for k := range g.cache {
				delete(g.cache, k)
				break
			}
		}
	}
	g.cache[ip] = geoCacheEntry{info: info, expiresAt: now.Add(ttl)}
}
