package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kardianos/service"
)

//go:embed web
var webFS embed.FS

// Server owns the HTTP (admin + HLS) and the source (Icecast push) listeners.
type Server struct {
	cfgMu    sync.RWMutex
	cfg      *Config
	cfgPath  string
	log      *log.Logger
	mounts   map[string]*Mount
	mountIdx atomic.Pointer[mountIndex]

	mux *http.ServeMux

	// Listener state, guarded by lnMu. The ports can change at runtime.
	lnMu               sync.Mutex
	httpLn             net.Listener
	sourceLn           net.Listener
	httpSrv            *http.Server
	activeListen       string
	activeSourceListen string

	connsMu sync.Mutex
	conns   map[net.Conn]struct{}

	startedAt time.Time

	upd          *updater
	geo          *geoResolver
	tunein       *tuneInNotifier
	underService bool
	svc          service.Service
	restarting   atomic.Bool
	trusted      atomic.Pointer[trustedProxySet]

	// Server statistics since start.
	bytesSent        atomic.Int64
	segRequests      atomic.Int64
	playlistRequests atomic.Int64
	peakListeners    atomic.Int64

	stopOnce sync.Once
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

type mountIndex struct {
	byPath map[string]*Mount
}

func (s *Server) refreshMountIndexLocked() {
	idx := make(map[string]*Mount, len(s.mounts))
	for path, m := range s.mounts {
		idx[path] = m
	}
	s.mountIdx.Store(&mountIndex{byPath: idx})
}

func NewServer(cfg *Config, cfgPath string, l *log.Logger) *Server {
	s := &Server{
		cfg:       cfg,
		cfgPath:   cfgPath,
		log:       l,
		mounts:    map[string]*Mount{},
		conns:     map[net.Conn]struct{}{},
		stopCh:    make(chan struct{}),
		startedAt: time.Now(),
		upd:       newUpdater(l),
		geo:       newGeoResolver(l),
		tunein:    newTuneInNotifier(l),
	}
	for _, mc := range cfg.Mounts {
		s.mounts[mc.Path] = newMount(mc, cfg.HLS)
	}
	s.setTrustedProxies(cfg.TrustedProxies)
	s.refreshMountIndexLocked()
	s.mux = http.NewServeMux()
	s.routes(s.mux)
	return s
}

// Serve binds the listeners and blocks until Shutdown is called.
func (s *Server) Serve() error {
	s.cfgMu.RLock()
	listen, sourceListen := s.cfg.Listen, s.cfg.SourceListen
	s.cfgMu.RUnlock()

	if err := s.startListeners(listen, sourceListen); err != nil {
		return err
	}
	s.log.Printf("impnlee Streaming Server %s started: web+HLS on %s, Icecast source on %s", appVersion, s.httpLn.Addr(), s.sourceLn.Addr())

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.maintenance()
	}()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.updateLoop()
	}()

	<-s.stopCh
	s.wg.Wait()
	return nil
}

func (s *Server) startListeners(listen, sourceListen string) error {
	s.lnMu.Lock()
	defer s.lnMu.Unlock()
	httpLn, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", listen, err)
	}
	sourceLn, err := net.Listen("tcp", sourceListen)
	if err != nil {
		httpLn.Close()
		return fmt.Errorf("source listen %s: %w", sourceListen, err)
	}
	s.httpLn = httpLn
	s.sourceLn = sourceLn
	s.activeListen = listen
	s.activeSourceListen = sourceListen
	s.startHTTPLocked(httpLn)
	s.startSourceLocked(sourceLn)
	return nil
}

func (s *Server) startHTTPLocked(ln net.Listener) {
	srv := &http.Server{
		Handler:           s.mux,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second, // also covers the playlist wait
		IdleTimeout:       30 * time.Second, // free idle listener connections sooner
		MaxHeaderBytes:    16 << 10,         // less memory per connection
	}
	s.httpSrv = srv
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			s.log.Printf("http server: %v", err)
		}
	}()
}

func (s *Server) startSourceLocked(ln net.Listener) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.acceptSources(ln)
	}()
}

// retireHTTPServer stops an old HTTP server after the save response has
// been written, so the request that triggered the port change completes.
func (s *Server) retireHTTPServer(srv *http.Server) {
	if srv == nil {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		time.Sleep(300 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			srv.Close()
		}
	}()
}

// rebind moves the HTTP and/or source listener to new addresses without a
// restart. Old listeners are closed first, so port swaps work. If a new
// address cannot be bound, the previous listeners are restored.
func (s *Server) rebind(listen, sourceListen string) error {
	s.lnMu.Lock()
	defer s.lnMu.Unlock()

	changeHTTP := listen != s.activeListen
	changeSource := sourceListen != s.activeSourceListen
	if !changeHTTP && !changeSource {
		return nil
	}
	oldListen, oldSourceAddr := s.activeListen, s.activeSourceListen

	var oldHTTP net.Listener
	var oldSourceLn net.Listener
	if changeHTTP {
		oldHTTP = s.httpLn
		oldSrv := s.httpSrv
		s.httpSrv = nil
		s.httpLn = nil
		// Close only the listener now to free the port. Open connections
		// (including the save request) stay alive until the response is sent.
		if oldHTTP != nil {
			oldHTTP.Close()
		}
		s.retireHTTPServer(oldSrv)
	}
	if changeSource {
		oldSourceLn = s.sourceLn
		s.sourceLn = nil
		oldSourceLn.Close()
	}

	restore := func() {
		if oldHTTP != nil {
			ln, err := net.Listen("tcp", oldListen)
			if err != nil {
				s.log.Printf("could not restore web listener on %s: %v", oldListen, err)
			} else {
				s.httpLn = ln
				s.startHTTPLocked(ln)
			}
		}
		if oldSourceLn != nil {
			ln, err := net.Listen("tcp", oldSourceAddr)
			if err != nil {
				s.log.Printf("could not restore source listener on %s: %v", oldSourceAddr, err)
			} else {
				s.sourceLn = ln
				s.startSourceLocked(ln)
			}
		}
	}

	if changeHTTP {
		ln, err := net.Listen("tcp", listen)
		if err != nil {
			restore()
			return fmt.Errorf("cannot use web port %s: %w", listen, err)
		}
		s.httpLn = ln
		s.activeListen = listen
		s.startHTTPLocked(ln)
	}
	if changeSource {
		ln, err := net.Listen("tcp", sourceListen)
		if err != nil {
			if changeHTTP && s.httpLn != nil {
				// Stop the just-started web listener before restoring the old one.
				newSrv := s.httpSrv
				s.httpLn.Close()
				s.httpLn = nil
				s.httpSrv = nil
				s.activeListen = oldListen
				if newSrv != nil {
					newSrv.Close()
				}
			}
			restore()
			return fmt.Errorf("cannot use source port %s: %w", sourceListen, err)
		}
		s.sourceLn = ln
		s.activeSourceListen = sourceListen
		s.startSourceLocked(ln)
	}
	return nil
}

// Shutdown stops the listeners, drops active sources and waits for goroutines.
func (s *Server) Shutdown(timeout time.Duration) {
	s.stopOnce.Do(func() {
		close(s.stopCh)
		s.lnMu.Lock()
		sourceLn := s.sourceLn
		httpSrv := s.httpSrv
		s.sourceLn = nil
		s.httpSrv = nil
		s.lnMu.Unlock()
		if sourceLn != nil {
			sourceLn.Close()
		}
		// Drop the sources first. StopSource closes raw audio listeners, so
		// long-lived stream requests finish and HTTP shutdown does not wait
		// for its full timeout.
		s.connsMu.Lock()
		for c := range s.conns {
			c.Close()
		}
		s.connsMu.Unlock()
		for _, m := range s.mounts {
			m.StopSource()
		}
		if httpSrv != nil {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			httpSrv.Shutdown(ctx)
			cancel()
		}
	})
}

func (s *Server) maintenance() {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case now := <-t.C:
			s.cfgMu.RLock()
			for _, m := range s.mounts {
				m.cleanupListeners(now)
			}
			s.cfgMu.RUnlock()
			total, _, _ := s.countListeners(now)
			s.noteListenerPeak(total)
		}
	}
}

// adminFileHandler serves the embedded admin UI. The HTML and unversioned
// files must be revalidated on every load, so an update shows at once even
// behind a caching proxy. Files with ?v=<appVersion> can be cached for a year.
func adminFileHandler(webRoot fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(webRoot))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		versioned := r.URL.Query().Get("v") == appVersion
		if versioned && r.URL.Path != "/" && r.URL.Path != "/index.html" {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		fileServer.ServeHTTP(w, r)
	})
}

func (s *Server) routes(mux *http.ServeMux) {
	webRoot, _ := fs.Sub(webFS, "web")

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		// The start time lets the admin page tell when a restart is done.
		w.Header().Set("X-Impnlee-Start", strconv.FormatInt(s.startedAt.UnixNano(), 10))
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/hls/", s.handleHLS)
	mux.HandleFunc("/api/", s.handleAPI)
	mux.HandleFunc("/status-json.xsl", s.handleStatusJSON)
	mux.HandleFunc("/status.xsl", s.handleStatusPage)
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/status.xsl", http.StatusFound)
	})
	for _, path := range []string{"/admin/metadata", "/admin/metadata.xsl", "/admin/metadata.json", "/admin.cgi"} {
		mux.HandleFunc(path, s.handleMetadata)
	}
	mux.Handle("/admin/", http.StripPrefix("/admin/", adminFileHandler(webRoot)))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/admin/", http.StatusFound)
			return
		}
		if s.handleMountAlias(w, r) {
			return
		}
		http.NotFound(w, r)
	})
}

// handleMountAlias serves the Icecast-style raw audio relay on the bare mount
// path (/stream), and HLS on /stream/index.m3u8 and /stream/seg_N.ts in place
// of /hls/stream/... This keeps old Icecast players and <audio> tags working,
// and gives HLS players a direct playlist URL with no redirect. Browser page
// loads get the small HLS-first player page instead of raw audio.
func (s *Server) handleMountAlias(w http.ResponseWriter, r *http.Request) bool {
	rest := strings.TrimPrefix(r.URL.Path, "/")
	name, file, _ := strings.Cut(rest, "/")
	if name == "" {
		return false
	}
	if file == "" {
		m := s.mountByPath("/" + name)
		if m == nil {
			return false
		}
		if isPageRequest(r) {
			s.handlePlayerPage(w, r, m)
			return true
		}
		s.handleRawStream(w, r, m)
		return true
	}
	s.serveHLS(w, r, name, file, true)
	return true
}

// countListeners returns the current total of listeners, the number of live
// mounts and the number of configured mounts.
func (s *Server) countListeners(now time.Time) (listeners, live, total int) {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	for _, mc := range s.cfg.Mounts {
		total++
		if m := s.mounts[mc.Path]; m != nil {
			snap := m.snapshot(now)
			if snap.Active {
				live++
			}
			listeners += snap.Listeners
		}
	}
	return listeners, live, total
}

func (s *Server) noteListenerPeak(n int) {
	for {
		peak := s.peakListeners.Load()
		if int64(n) <= peak {
			return
		}
		if s.peakListeners.CompareAndSwap(peak, int64(n)) {
			return
		}
	}
}

func (s *Server) mountByPath(path string) *Mount {
	if idx := s.mountIdx.Load(); idx != nil {
		return idx.byPath[path]
	}
	return nil
}

func (s *Server) handleHLS(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/hls/")
	mountName, file, ok := strings.Cut(rest, "/")
	s.serveHLS(w, r, mountName, file, ok)
}

// serveHLS serves the playlist or a segment for one mount. The short mount
// alias and the /hls/ path both use it, so the alias does not clone the
// request on every listener poll.
func (s *Server) serveHLS(w http.ResponseWriter, r *http.Request, mountName, file string, hasFile bool) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !hasFile || mountName == "" || file == "" || strings.Contains(file, "/") {
		http.NotFound(w, r)
		return
	}
	m := s.mountByPath("/" + mountName)
	if m == nil {
		http.NotFound(w, r)
		return
	}
	if file == "master.m3u8" || file == "index.m3u8" {
		w.Header().Set("Vary", "Accept")
	}

	switch {
	case file == "master.m3u8":
		if isPageRequest(r) {
			s.handlePlayerPage(w, r, m)
			return
		}
		if _, ok := m.playlist(r.Context(), 8*time.Second); !ok {
			w.Header().Set("Retry-After", "2")
			w.Header().Set("Cache-Control", "no-cache, no-store")
			http.Error(w, "stream is not live", http.StatusServiceUnavailable)
			return
		}
		master, ok := m.masterPlaylist()
		if !ok {
			w.Header().Set("Retry-After", "2")
			w.Header().Set("Cache-Control", "no-cache, no-store")
			http.Error(w, "stream is not live", http.StatusServiceUnavailable)
			return
		}
		m.touchHLS(s.listenerIdentityFromRequest(r))
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-cache, no-store")
		w.Header().Set("Content-Length", strconv.Itoa(len(master)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			w.Write(master)
			s.playlistRequests.Add(1)
			s.bytesSent.Add(int64(len(master)))
		}
	case file == "index.m3u8":
		if isPageRequest(r) {
			s.handlePlayerPage(w, r, m)
			return
		}
		pl, ok := m.playlist(r.Context(), 8*time.Second)
		if !ok {
			w.Header().Set("Retry-After", "2")
			w.Header().Set("Cache-Control", "no-cache, no-store")
			http.Error(w, "stream is not live", http.StatusServiceUnavailable)
			return
		}
		m.touchHLS(s.listenerIdentityFromRequest(r))
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-cache, no-store")
		w.Header().Set("Content-Length", strconv.Itoa(len(pl)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			w.Write(pl)
			s.playlistRequests.Add(1)
			s.bytesSent.Add(int64(len(pl)))
		}
	case strings.HasSuffix(file, ".ts"):
		seg, ok := m.segment(file)
		if !ok {
			http.NotFound(w, r)
			return
		}
		m.touchHLS(s.listenerIdentityFromRequest(r))
		w.Header().Set("Content-Type", "video/mp2t")
		w.Header().Set("Cache-Control", "public, max-age=30")
		w.Header().Set("Content-Length", strconv.Itoa(len(seg.Data)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			w.Write(seg.Data)
			s.segRequests.Add(1)
			s.bytesSent.Add(int64(len(seg.Data)))
			m.noteSent(int64(len(seg.Data)))
		}
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *Server) checkAdmin(r *http.Request) bool {
	s.cfgMu.RLock()
	pw := s.cfg.AdminPassword
	s.cfgMu.RUnlock()
	if pw == "" {
		return false
	}
	_, pass, ok := r.BasicAuth()
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(pass), []byte(pw)) == 1
}

// ApplyConfig swaps in a validated config and updates live mounts.
func (s *Server) ApplyConfig(newCfg *Config) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	next := map[string]*MountConfig{}
	for i := range newCfg.Mounts {
		next[newCfg.Mounts[i].Path] = &newCfg.Mounts[i]
	}
	for path, m := range s.mounts {
		mc, ok := next[path]
		if !ok {
			m.retire()
			delete(s.mounts, path)
			continue
		}
		m.update(*mc, newCfg.HLS)
	}
	for path, mc := range next {
		if _, ok := s.mounts[path]; !ok {
			s.mounts[path] = newMount(*mc, newCfg.HLS)
		}
	}
	s.cfg = newCfg
	s.refreshMountIndexLocked()
	s.setTrustedProxies(newCfg.TrustedProxies)
}
