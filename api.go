package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"html"
	"net"
	"net/http"
	"strings"
	"time"
)

type mountStatus struct {
	Path            string             `json:"path"`
	Name            string             `json:"name"`
	Description     string             `json:"description"`
	Active          bool               `json:"active"`
	Codec           string             `json:"codec"`
	Profile         string             `json:"profile"`
	BitrateKbps     int                `json:"bitrate_kbps"`
	SampleRate      int                `json:"sample_rate"`
	Channels        int                `json:"channels"`
	Source          string             `json:"source"`
	UptimeSec       int64              `json:"uptime_sec"`
	Listeners       int                `json:"listeners"`
	ListenerDetails []ListenerSnapshot `json:"listener_details,omitempty"`
	Segments        int                `json:"segments"`
	Title           string             `json:"title"`
	StationName     string             `json:"station_name"`
	StationDesc     string             `json:"station_description"`
	Genre           string             `json:"genre"`
	URL             string             `json:"url"`
	StreamURL       string             `json:"stream_url"`
	RawURL          string             `json:"raw_url"`
	HLSURL          string             `json:"hls_url"`
	EncoderURL      string             `json:"encoder_url"`
}

type statusResponse struct {
	Version      string        `json:"version"`
	ConfigPath   string        `json:"config_path"`
	Listen       string        `json:"listen"`
	SourceListen string        `json:"source_listen"`
	HLS          HLSConfig     `json:"hls"`
	Mounts       []mountStatus `json:"mounts"`
}

func requestHostName(r *http.Request) string {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "" {
		host = "localhost"
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return host
}

// isProxiedRequest reports whether the request came through a trusted proxy
// that forwarded the client address or the original scheme.
func (s *Server) isProxiedRequest(r *http.Request) bool {
	if _, trusted := s.resolveClientIP(r); !trusted {
		return false
	}
	return r.Header.Get("X-Forwarded-For") != "" ||
		r.Header.Get("X-Real-IP") != "" ||
		r.Header.Get("CF-Connecting-IP") != "" ||
		r.Header.Get("X-Forwarded-Proto") != ""
}

// localSourceHost returns the address for the encoder that works on the server
// PC or the local network. A public proxy normally forwards only the web port,
// so its host name must not appear in the encoder URL.
func localSourceHost(sourceListen string) string {
	if host, _, err := net.SplitHostPort(sourceListen); err == nil {
		host = strings.Trim(host, "[]")
		if host != "" {
			if ip := net.ParseIP(host); ip == nil {
				return host // a host name such as localhost or a LAN name
			} else if !ip.IsUnspecified() {
				return host
			}
		}
	}
	// Prefer the private address of the default outbound route. This avoids
	// virtual adapters (VPN, Docker, WSL) that also have private addresses.
	if conn, err := net.Dial("udp", "8.8.8.8:80"); err == nil {
		addr, ok := conn.LocalAddr().(*net.UDPAddr)
		conn.Close()
		if ok && addr.IP != nil && addr.IP.To4() != nil && addr.IP.IsPrivate() {
			return addr.IP.String()
		}
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP.IsLoopback() || ipNet.IP.To4() == nil {
				continue
			}
			if ipNet.IP.IsPrivate() {
				return ipNet.IP.String()
			}
		}
	}
	return "127.0.0.1"
}

func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
		return strings.TrimSpace(strings.Split(p, ",")[0])
	}
	return "http"
}

func hlsURLFor(r *http.Request, mountPath string) string {
	return fmt.Sprintf("%s://%s/%s", requestScheme(r), r.Host, strings.TrimPrefix(mountPath, "/"))
}

func sourcePortOf(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return "8000"
	}
	return port
}

func (s *Server) handleAPI(w http.ResponseWriter, r *http.Request) {
	// Public, read-only stream API (no password needed).
	if r.URL.Path == "/api/streams" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		s.handleStreams(w, r)
		return
	}
	if !s.checkAdmin(r) {
		w.Header().Set("WWW-Authenticate", `Basic realm="impnlee Streaming Server Admin", charset="UTF-8"`)
		writeJSONError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	switch r.URL.Path {
	case "/api/status":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleStatus(w, r)
	case "/api/update":
		s.handleUpdate(w, r)
	case "/api/restart":
		s.handleRestart(w, r)
	case "/api/config":
		switch r.Method {
		case http.MethodGet:
			s.cfgMu.RLock()
			cfg := s.cfg.Clone()
			s.cfgMu.RUnlock()
			writeJSON(w, http.StatusOK, cfg)
		case http.MethodPut, http.MethodPost:
			s.handleConfigSave(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	default:
		writeJSONError(w, http.StatusNotFound, "not found")
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	s.cfgMu.RLock()
	cfg := s.cfg.Clone()
	mounts := make([]*Mount, 0, len(cfg.Mounts))
	for _, mc := range cfg.Mounts {
		if m := s.mounts[mc.Path]; m != nil {
			mounts = append(mounts, m)
		}
	}
	s.cfgMu.RUnlock()

	now := time.Now()
	host := requestHostName(r)
	srcPort := sourcePortOf(cfg.SourceListen)

	resp := statusResponse{
		Version:      appVersion,
		ConfigPath:   s.cfgPath,
		Listen:       cfg.Listen,
		SourceListen: cfg.SourceListen,
		HLS:          cfg.HLS,
		Mounts:       make([]mountStatus, 0, len(mounts)),
	}
	for _, m := range mounts {
		snap := m.snapshotWithListeners(now)
		// Location and ISP come from the IP lookup cache. This is the admin
		// API only; the public status page never sees these fields.
		if cfg.ListenerLookup {
			for i := range snap.ListenerDetails {
				l := &snap.ListenerDetails[i]
				info := s.geo.lookup(l.IP)
				if l.Country == "" {
					l.Country = info.country
				}
				l.Region = info.region
				l.City = info.city
				l.ISP = info.isp
			}
		}
		ms := mountStatus{
			Path:            snap.Path,
			Name:            snap.Name,
			Description:     snap.Description,
			Active:          snap.Active,
			Codec:           snap.Codec,
			Profile:         snap.Profile,
			BitrateKbps:     (snap.Bitrate + 500) / 1000,
			SampleRate:      snap.SampleRate,
			Channels:        snap.Channels,
			Listeners:       snap.Listeners,
			ListenerDetails: snap.ListenerDetails,
			Segments:        snap.Segments,
			Title:           snap.Title,
			StationName:     snap.StationName,
			StationDesc:     snap.StationDesc,
			Genre:           snap.StationGenre,
			URL:             snap.StationURL,
		}
		if snap.Active {
			ms.Source = snap.Source
			ms.UptimeSec = int64(now.Sub(snap.StartedAt).Seconds())
			if ms.UptimeSec < 0 {
				ms.UptimeSec = 0
			}
		}
		name := strings.TrimPrefix(snap.Path, "/")
		ms.StreamURL = hlsURLFor(r, snap.Path)
		ms.RawURL = ms.StreamURL
		ms.HLSURL = ms.StreamURL + "/index.m3u8"
		pw := cfg.SourcePassword
		// The mount password may override the global one; only the admin sees this.
		for _, mc := range cfg.Mounts {
			if mc.Path == snap.Path && mc.Password != "" {
				pw = mc.Password
				break
			}
		}
		encoderHost := strings.Trim(host, "[]")
		if s.isProxiedRequest(r) {
			encoderHost = localSourceHost(cfg.SourceListen)
		}
		ms.EncoderURL = fmt.Sprintf("icecast://source:%s@%s/%s", pw, net.JoinHostPort(encoderHost, srcPort), name)
		resp.Mounts = append(resp.Mounts, ms)
	}
	writeJSON(w, http.StatusOK, resp)
}

// streamInfo is the public view of a stream, used by GET /api/streams.
type streamInfo struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Genre       string `json:"genre"`
	URL         string `json:"url"`
	Title       string `json:"title"`
	Active      bool   `json:"active"`
	Codec       string `json:"codec"`
	Profile     string `json:"profile"`
	BitrateKbps int    `json:"bitrate_kbps"`
	SampleRate  int    `json:"sample_rate"`
	Channels    int    `json:"channels"`
	Listeners   int    `json:"listeners"`
	UptimeSec   int64  `json:"uptime_sec"`
	StreamURL   string `json:"stream_url"`
	RawURL      string `json:"raw_url"`
	HLSURL      string `json:"hls_url"`
}

type streamsResponse struct {
	Streams []streamInfo `json:"streams"`
}

// handleStreams serves the public stream API. Station fields come from the
// source ICY headers; title is the latest icy-title.
func (s *Server) handleStreams(w http.ResponseWriter, r *http.Request) {
	s.cfgMu.RLock()
	mounts := make([]*Mount, 0, len(s.cfg.Mounts))
	for _, mc := range s.cfg.Mounts {
		if m := s.mounts[mc.Path]; m != nil {
			mounts = append(mounts, m)
		}
	}
	s.cfgMu.RUnlock()

	now := time.Now()
	resp := streamsResponse{Streams: make([]streamInfo, 0, len(mounts))}
	for _, m := range mounts {
		snap := m.snapshot(now)
		si := streamInfo{
			Path:        snap.Path,
			Name:        snap.Name,
			Description: snap.Description,
			Genre:       snap.StationGenre,
			URL:         snap.StationURL,
			Title:       snap.Title,
			Active:      snap.Active,
			Codec:       snap.Codec,
			Profile:     snap.Profile,
			BitrateKbps: (snap.Bitrate + 500) / 1000,
			SampleRate:  snap.SampleRate,
			Channels:    snap.Channels,
			Listeners:   snap.Listeners,
		}
		if snap.StationName != "" {
			si.Name = snap.StationName
		}
		if snap.StationDesc != "" {
			si.Description = snap.StationDesc
		}
		si.StreamURL = hlsURLFor(r, snap.Path)
		si.RawURL = si.StreamURL
		si.HLSURL = si.StreamURL + "/index.m3u8"
		if snap.Active {
			si.UptimeSec = int64(now.Sub(snap.StartedAt).Seconds())
			if si.UptimeSec < 0 {
				si.UptimeSec = 0
			}
		}
		resp.Streams = append(resp.Streams, si)
	}
	writeJSON(w, http.StatusOK, resp)
}

// onlyMountPath returns the only live mount path. If no source is live, it
// returns the only configured mount path. It returns "" when the choice is
// ambiguous.
func (s *Server) onlyMountPath() string {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	live := ""
	liveCount := 0
	for _, mc := range s.cfg.Mounts {
		m := s.mounts[mc.Path]
		if m == nil || !m.isActive() {
			continue
		}
		live = mc.Path
		liveCount++
	}
	if liveCount == 1 {
		return live
	}
	if liveCount == 0 && len(s.cfg.Mounts) == 1 {
		return s.cfg.Mounts[0].Path
	}
	return ""
}

func (s *Server) checkMetadataAuth(r *http.Request, mountPath string) bool {
	s.cfgMu.RLock()
	adminPW := s.cfg.AdminPassword
	sourcePW := s.cfg.SourcePassword
	if mountPath != "" {
		for _, mc := range s.cfg.Mounts {
			if mc.Path == mountPath && mc.Password != "" {
				sourcePW = mc.Password
				break
			}
		}
	}
	s.cfgMu.RUnlock()
	match := func(pass string) bool {
		if pass == "" {
			return false
		}
		if adminPW != "" && subtle.ConstantTimeCompare([]byte(pass), []byte(adminPW)) == 1 {
			return true
		}
		return mountPath != "" && sourcePW != "" && subtle.ConstantTimeCompare([]byte(pass), []byte(sourcePW)) == 1
	}
	if _, pass, ok := r.BasicAuth(); ok && match(pass) {
		return true
	}
	// Shoutcast-style encoders send the password as a form or query value.
	// Icecast accepts this style on /admin.cgi; also accept it on /admin/metadata.
	for _, key := range []string{"pass", "password"} {
		if match(r.FormValue(key)) {
			return true
		}
	}
	return false
}

func metadataError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	fmt.Fprintf(w, "<?xml version=\"1.0\"?>\n<iceresponse><message>%s</message><return>0</return></iceresponse>\n", html.EscapeString(msg))
}

func formHas(r *http.Request, key string) bool {
	_, ok := r.Form[key]
	return ok
}

// handleMetadata implements the Icecast admin metadata endpoints:
//
//	/admin/metadata?mount=/stream&mode=updinfo&song=Artist - Title
//	/admin.cgi?pass=PASSWORD&mode=updinfo&song=Artist - Title
//
// It accepts the admin password or the source password of the mount. The song
// can also be given as separate artist and title parameters, or as icy-title.
// Like Icecast, the endpoint works on both the web port and the source port.
func (s *Server) handleMetadata(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		metadataError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	}
	if err := r.ParseForm(); err != nil {
		metadataError(w, http.StatusBadRequest, "invalid parameters")
		return
	}
	mountPath := strings.TrimSpace(r.FormValue("mount"))
	if mountPath == "" {
		mountPath = strings.TrimSpace(r.FormValue("mountpoint"))
	}
	if mountPath == "" && r.URL.Path == "/admin.cgi" {
		// Shoutcast-style clients often omit the mount. Use the only live
		// mount, or the only configured mount, when there is no ambiguity.
		mountPath = s.onlyMountPath()
	}
	if mountPath == "" {
		metadataError(w, http.StatusBadRequest, "missing mount parameter")
		return
	}
	if !strings.HasPrefix(mountPath, "/") {
		mountPath = "/" + mountPath
	}
	mountPath = strings.TrimRight(mountPath, "/")

	if !s.checkMetadataAuth(r, mountPath) {
		w.Header().Set("WWW-Authenticate", `Basic realm="Icecast2 Server", charset="UTF-8"`)
		metadataError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	m := s.mountByPath(mountPath)
	if m == nil {
		metadataError(w, http.StatusNotFound, "mount point not found: "+mountPath)
		return
	}
	if mode := strings.TrimSpace(r.FormValue("mode")); mode != "" && mode != "updinfo" {
		metadataError(w, http.StatusBadRequest, "unsupported mode: "+mode)
		return
	}
	if !formHas(r, "song") && !formHas(r, "title") && !formHas(r, "artist") && !formHas(r, "icy-title") {
		metadataError(w, http.StatusBadRequest, "missing song parameter")
		return
	}

	song := strings.TrimSpace(r.FormValue("song"))
	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		title = strings.TrimSpace(r.FormValue("icy-title"))
	}
	artist := strings.TrimSpace(r.FormValue("artist"))
	if song == "" {
		switch {
		case artist != "" && title != "":
			song = artist + " - " + title
		case title != "":
			song = title
		case artist != "":
			song = artist
		}
	}

	m.SetTitle(song)
	s.notifyTuneIn(mountPath, song)
	s.log.Printf("metadata updated mount=%s title=%q by %s", mountPath, song, s.clientIP(r))

	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "<?xml version=\"1.0\"?>\n<iceresponse><message>Metadata update successful</message><return>1</return></iceresponse>\n")
}

func (s *Server) handleConfigSave(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	body := http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	next := &Config{}
	if err := dec.Decode(next); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	next.Normalize()
	if err := next.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	s.cfgMu.RLock()
	oldListen, oldSourceListen := s.cfg.Listen, s.cfg.SourceListen
	s.cfgMu.RUnlock()

	// Move the listeners first. If a port is busy, nothing is saved.
	if err := s.rebind(next.Listen, next.SourceListen); err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	if err := SaveConfig(s.cfgPath, next); err != nil {
		if rbErr := s.rebind(oldListen, oldSourceListen); rbErr != nil {
			s.log.Printf("could not restore old ports: %v", rbErr)
		}
		writeJSONError(w, http.StatusInternalServerError, "could not save config: "+err.Error())
		return
	}
	s.ApplyConfig(next)
	s.log.Printf("configuration saved by %s (web %s, source %s)", s.clientIP(r), next.Listen, next.SourceListen)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "Configuration saved and applied.",
	})
}
