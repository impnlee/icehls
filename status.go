package main

import (
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"
)

// iceSource is one stream in the Icecast-compatible /status-json.xsl output.
type iceSource struct {
	AudioInfo         string `json:"audio_info"`
	Bitrate           int    `json:"bitrate"`
	Channels          int    `json:"channels"`
	Genre             string `json:"genre,omitempty"`
	IceBitrate        int    `json:"ice-bitrate"`
	Mount             string `json:"mount"`
	Listeners         int    `json:"listeners"`
	ListenerPeak      int    `json:"listener_peak"`
	TotalBytesSent    int64  `json:"total_bytes_sent"`
	ListenURL         string `json:"listenurl"`
	HLSURL            string `json:"hls_url"`
	RawURL            string `json:"raw_url"`
	SampleRate        int    `json:"samplerate"`
	ServerDescription string `json:"server_description,omitempty"`
	ServerName        string `json:"server_name,omitempty"`
	ServerType        string `json:"server_type"`
	ServerURL         string `json:"server_url,omitempty"`
	StreamStart       string `json:"stream_start"`
	StreamStartISO    string `json:"stream_start_iso8601"`
	Title             string `json:"title"`
}

// mountSnapshots returns the state of every configured mount, in config order.
// It does not build the listener detail list.
func (s *Server) mountSnapshots(now time.Time) []MountSnapshot {
	return s.mountSnapshotsMode(now, false)
}

// mountSnapshotsWithListeners also builds listener details for the status page.
func (s *Server) mountSnapshotsWithListeners(now time.Time) []MountSnapshot {
	return s.mountSnapshotsMode(now, true)
}

func (s *Server) mountSnapshotsMode(now time.Time, withListeners bool) []MountSnapshot {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	out := make([]MountSnapshot, 0, len(s.cfg.Mounts))
	for _, mc := range s.cfg.Mounts {
		if m := s.mounts[mc.Path]; m != nil {
			out = append(out, m.snapshotMode(now, withListeners))
		}
	}
	return out
}

func makeIceSource(r *http.Request, snap MountSnapshot) iceSource {
	kbps := (snap.Bitrate + 500) / 1000
	name := snap.Name
	if snap.StationName != "" {
		name = snap.StationName
	}
	desc := snap.Description
	if snap.StationDesc != "" {
		desc = snap.StationDesc
	}
	serverType := "audio/mpeg"
	if snap.Codec == "AAC" {
		serverType = "audio/aac"
	}
	rawURL := hlsURLFor(r, snap.Path)
	return iceSource{
		AudioInfo:         fmt.Sprintf("channels=%d;samplerate=%d;bitrate=%d", snap.Channels, snap.SampleRate, kbps),
		Bitrate:           kbps,
		Channels:          snap.Channels,
		Genre:             snap.StationGenre,
		IceBitrate:        kbps,
		Mount:             snap.Path,
		Listeners:         snap.Listeners,
		ListenerPeak:      snap.ListenerPeak,
		TotalBytesSent:    snap.BytesSent,
		ListenURL:         rawURL,
		HLSURL:            rawURL + "/index.m3u8",
		RawURL:            rawURL,
		SampleRate:        snap.SampleRate,
		ServerDescription: desc,
		ServerName:        name,
		ServerType:        serverType,
		ServerURL:         snap.StationURL,
		StreamStart:       snap.StartedAt.Format(time.RFC1123Z),
		StreamStartISO:    snap.StartedAt.Format(time.RFC3339),
		Title:             snap.Title,
	}
}

// handleStatusJSON serves an Icecast 2 compatible /status-json.xsl document.
// It lists only live sources, like Icecast does. With one live source,
// "source" is an object; with more, it is an array. Add ?mount=/name to
// select one mount.
func (s *Server) handleStatusJSON(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")

	filter := strings.TrimSpace(r.URL.Query().Get("mount"))
	if filter != "" && !strings.HasPrefix(filter, "/") {
		filter = "/" + filter
	}

	now := time.Now()
	snaps := s.mountSnapshots(now)
	sources := make([]iceSource, 0, 2)
	totalListeners, liveMounts := 0, 0
	for _, snap := range snaps {
		totalListeners += snap.Listeners
		if !snap.Active {
			continue
		}
		liveMounts++
		if filter != "" && snap.Path != filter {
			continue
		}
		sources = append(sources, makeIceSource(r, snap))
	}
	totalMounts := len(snaps)

	s.noteListenerPeak(totalListeners)
	host := requestHostName(r)
	icestats := map[string]any{
		"admin":                "admin@" + host,
		"clients":              totalListeners,
		"host":                 host,
		"listener_peak":        int(s.peakListeners.Load()),
		"listeners":            totalListeners,
		"location":             "",
		"server_id":            "impnlee Streaming Server/" + appVersion,
		"server_name":          "impnlee Streaming Server",
		"server_start":         s.startedAt.Format(time.RFC1123Z),
		"server_start_iso8601": s.startedAt.Format(time.RFC3339),
		"sources":              liveMounts,
		"streams":              totalMounts,
	}
	if len(sources) == 1 {
		icestats["source"] = sources[0]
	} else if len(sources) > 1 {
		icestats["source"] = sources
	}
	writeJSON(w, http.StatusOK, map[string]any{"icestats": icestats})
}

type statusRow struct {
	Mount       string
	StreamURL   string
	ListenURL   string
	ServerName  string
	Description string
	Genre       string
	URL         string
	Listeners   int
	Peak        int
	Title       string
	Bitrate     int
	Codec       string
	Uptime      string
}

type statusListenerRow struct {
	Mount     string
	IP        string
	Country   string
	UserAgent string
	Duration  string
	Via       string
}

type statusPageData struct {
	ServerStart    string
	ServerID       string
	ServerName     string
	Host           string
	Admin          string
	ServerUptime   string
	LiveMounts     int
	TotalMounts    int
	TotalListeners int
	ListenerPeak   int
	BytesSent      string
	Bandwidth      int
	PlaylistReqs   int64
	SegmentReqs    int64
	Rows           []statusRow
	HasRows        bool
	ListenerRows   []statusListenerRow
	HasListeners   bool

	AdminURL    string
	StatusURL   string
	JSONURL     string
	StreamsURL  string
	MetadataURL string
	JSSnippet   string
	URLSnippet  string
	CurlExample string
	SampleJSON  string
	UpdateTitle string
}

var statusPageTmpl = template.Must(template.New("status").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="refresh" content="15">
<title>impnlee Streaming Server — Status</title>
<link rel="icon" type="image/x-icon" href="https://impnlee.com/assets/favicon.ico">
<link rel="preconnect" href="https://fonts.googleapis.com">
<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link href="https://fonts.googleapis.com/css2?family=Space+Grotesk:wght@700&display=swap" rel="stylesheet">
<style>
  :root { --bg:#0f1115; --panel:#171a21; --line:#2a2f3a; --text:#e7e9ee; --muted:#8b93a3; --accent:#ffb454; --live:#46d18a; }
  * { box-sizing: border-box; }
  body { margin:0; background:var(--bg); color:var(--text); font:15px/1.55 -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif; }
  .wrap { max-width: 980px; margin: 0 auto; padding: 26px 20px 70px; }
  h1 { font-size: 24px; margin: 0 0 4px; display: flex; align-items: center; flex-wrap: wrap; gap: 12px; }
  .brand-lockup { display: inline-flex; align-items: center; gap: .5rem; text-decoration: none; color: inherit; }
  .brand-mark { width: clamp(36px, 4.5vw, 44px); height: auto; filter: drop-shadow(0 4px 14px rgba(61,107,245,.55)); }
  .brand-word { font-family: "Space Grotesk", "Inter", system-ui, -apple-system, "Segoe UI", Roboto, sans-serif; font-weight: 700; font-size: 26px; line-height: 1; letter-spacing: -.04em; background: linear-gradient(100deg, #9fe9ff 0%, #b9b6ff 55%, #d3b0ff 100%); -webkit-background-clip: text; background-clip: text; -webkit-text-fill-color: transparent; color: transparent; }
  .brand-title { font-weight: 650; }
  h2 { font-size: 15px; text-transform: uppercase; letter-spacing: .7px; color: var(--muted); margin: 34px 0 10px; }
  h3 { font-size: 15px; margin: 22px 0 8px; }
  p { margin: 8px 0; }
  a { color: var(--accent); }
  .sub { color: var(--muted); font-size: 13px; margin: 0 0 8px; }
  table { width:100%; border-collapse: collapse; background: var(--panel); border: 1px solid var(--line); border-radius: 8px; overflow: hidden; }
  th, td { text-align: left; padding: 9px 12px; border-bottom: 1px solid var(--line); vertical-align: top; }
  th { font-size: 12px; text-transform: uppercase; letter-spacing: .6px; color: var(--muted); background: #14171d; }
  tr:last-child td { border-bottom: none; }
  td.title { color: var(--accent); font-weight: 600; }
  .badge { color: var(--live); font-weight: 600; }
  code { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 13px; background:#10131a; border:1px solid var(--line); border-radius:5px; padding:1px 5px; word-break: break-all; }
  pre { background: var(--panel); border: 1px solid var(--line); border-radius: 8px; padding: 12px 14px; overflow-x: auto; margin: 8px 0 14px; }
  pre code { background: none; border: none; padding: 0; word-break: normal; }
  .hint { color: var(--muted); font-size: 13px; }
  .cols td { background: var(--panel); }
  .docs th:first-child { width: 42%; }
  .stat-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 14px; }
  @media (max-width: 720px) { .stat-grid { grid-template-columns: 1fr; } }
  table.kv td:first-child { color: var(--muted); width: 48%; }
  table.kv td:last-child { font-weight: 600; overflow-wrap: anywhere; }
  .table-scroll { overflow-x: auto; border-radius: 8px; }
  .table-scroll table { min-width: 1020px; }
  .table-scroll th, .table-scroll td { white-space: nowrap; }
  .table-scroll td.title, .table-scroll td.desc { white-space: normal; min-width: 150px; }
  .table-scroll table.listeners { min-width: 760px; }
  .table-scroll table.listeners td.ua { white-space: normal; min-width: 220px; max-width: 420px; overflow-wrap: anywhere; }
</style>
</head>
<body>
<div class="wrap">
  <h1>
    <a class="brand-lockup" href="https://impnlee.com" target="_blank" rel="noopener" title="impnlee">
      <img class="brand-mark" src="https://impnlee.com/assets/mark.webp" alt="" width="720" height="519" onerror="this.style.display='none'">
      <span class="brand-word">impnlee</span>
    </a>
    <span class="brand-title">Streaming Server</span>
  </h1>
  <p class="sub">Server started {{.ServerStart}} &middot; <a href="{{.AdminURL}}">Admin page</a> &middot; This page refreshes every 15 seconds.</p>

  <h2>Server statistics</h2>
  <div class="stat-grid">
    <table class="kv">
      <tr><th colspan="2">Server information</th></tr>
      <tr><td>Server ID</td><td>{{.ServerID}}</td></tr>
      <tr><td>Server name</td><td>{{.ServerName}}</td></tr>
      <tr><td>Server start</td><td>{{.ServerStart}}</td></tr>
      <tr><td>Uptime</td><td>{{.ServerUptime}}</td></tr>
      <tr><td>Host</td><td>{{.Host}}</td></tr>
      <tr><td>Admin</td><td>{{.Admin}}</td></tr>
    </table>
    <table class="kv">
      <tr><th colspan="2">Listener and stream statistics</th></tr>
      <tr><td>Streams live / total</td><td>{{.LiveMounts}} / {{.TotalMounts}}</td></tr>
      <tr><td>Listeners now</td><td>{{.TotalListeners}}</td></tr>
      <tr><td>Listener peak</td><td>{{.ListenerPeak}}</td></tr>
      <tr><td>Bandwidth (average)</td><td>{{.Bandwidth}} kbps</td></tr>
      <tr><td>Data sent to listeners</td><td>{{.BytesSent}}</td></tr>
      <tr><td>HLS requests</td><td>{{.PlaylistReqs}} playlists, {{.SegmentReqs}} segments</td></tr>
    </table>
  </div>

  <h2>Mount points</h2>
  {{if .HasRows}}
  <div class="table-scroll">
  <table>
    <tr>
      <th>Mount</th><th>Listen</th><th>Server Name</th><th>Description</th><th>Genre</th>
      <th>URL</th><th>Listeners</th><th>Peak</th><th>Now Playing</th><th>Bitrate</th><th>Format</th><th>Uptime</th>
    </tr>
    {{range .Rows}}
    <tr>
      <td><span class="badge">&#9679;</span> <code>{{.Mount}}</code></td>
      <td><a href="{{.StreamURL}}">Audio stream</a> &middot; <a href="{{.ListenURL}}">HLS playlist</a></td>
      <td>{{.ServerName}}</td>
      <td class="desc">{{.Description}}</td>
      <td>{{.Genre}}</td>
      <td>{{if .URL}}<a href="{{.URL}}" rel="nofollow">{{.URL}}</a>{{end}}</td>
      <td>{{.Listeners}}</td>
      <td>{{.Peak}}</td>
      <td class="title">{{if .Title}}{{.Title}}{{else}}&mdash;{{end}}</td>
      <td>{{.Bitrate}} kbps</td>
      <td>{{.Codec}}</td>
      <td>{{.Uptime}}</td>
    </tr>
    {{end}}
  </table>
  </div>
  {{else}}
  <p>No streams are currently connected.</p>
  {{end}}

  <h2>Current listeners</h2>
  {{if .HasListeners}}
  <div class="table-scroll">
  <table class="listeners">
    <tr><th>Mount</th><th>IP address</th><th>Country</th><th>User agent</th><th>Listening time</th><th>Via</th></tr>
    {{range .ListenerRows}}
    <tr>
      <td><code>{{.Mount}}</code></td>
      <td>{{.IP}}</td>
      <td>{{if .Country}}{{.Country}}{{else}}&mdash;{{end}}</td>
      <td class="ua">{{.UserAgent}}</td>
      <td>{{.Duration}}</td>
      <td>{{.Via}}</td>
    </tr>
    {{end}}
  </table>
  </div>
  <p class="hint">IP addresses are masked on this public page. The admin page shows the full address.</p>
  {{else}}
  <p>No listeners are connected now.</p>
  {{end}}

  <h2>How to get song titles</h2>
  <p>Websites and apps that read an Icecast server can use these addresses. They are public, need no password, and send CORS headers so a page on another domain can fetch them.</p>
  <table class="docs">
    <tr><th>What you get</th><th>Address</th></tr>
    <tr><td>Icecast status JSON: song title, station name, listeners</td><td><code>{{.JSONURL}}</code></td></tr>
    <tr><td>Same data in a simpler JSON form</td><td><code>{{.StreamsURL}}</code></td></tr>
    <tr><td>This status page</td><td><code>{{.StatusURL}}</code></td></tr>
  </table>
  <p class="hint">Use your public address for this server (the one that <code>xfmnaga.impnlee.com</code> and <code>impnlee.com</code> reach it on) instead of the address in these examples. If the server is behind a proxy, add the public host and port. Each live source has <code>raw_url</code> (raw audio) and <code>hls_url</code> (HLS playlist) in the status JSON; <code>/api/streams</code> has the same fields.</p>

  <h3>Read the title in a web page (JavaScript)</h3>
  <pre><code>{{.JSSnippet}}</code></pre>
  <p class="hint">When only one stream is live, <code>icestats.source</code> is one object. When two or more are live, it is an array. The example handles both.</p>

  <h3>Read the stream URLs (JavaScript)</h3>
  <pre><code>{{.URLSnippet}}</code></pre>
  <p class="hint">Use <code>raw_url</code> in <code>&lt;audio&gt;</code> tags and old Icecast players. Use <code>hls_url</code> in HLS players such as Safari, VLC and hls.js. The example uses <code>listenurl</code> when <code>raw_url</code> is missing, so it also works with a standard Icecast server.</p>

  <h3>Example response</h3>
  <pre><code>{{.SampleJSON}}</code></pre>

  <h3>Read it from a script (curl)</h3>
  <pre><code>{{.CurlExample}}</code></pre>

  <h3>Set the song title (encoder or script)</h3>
  <p>Send the Icecast metadata update request with the admin password or the source password of that mount:</p>
  <pre><code>{{.UpdateTitle}}</code></pre>
  <p class="hint">The new title shows up in <code>title</code> in the status JSON, on this page, and in the admin page. The title is cleared when a new source connects.</p>
</div>
</body>
</html>
`))

// handleStatusPage serves an Icecast-style public status page.
func (s *Server) handleStatusPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")

	now := time.Now()
	base := requestScheme(r) + "://" + r.Host
	host := requestHostName(r)
	snaps := s.mountSnapshotsWithListeners(now)
	// When a trusted proxy does not send CF-IPCountry, the country comes from
	// the IP lookup cache. This page shows only the country, not the other
	// lookup fields.
	s.cfgMu.RLock()
	lookupCountry := s.cfg.ListenerLookup
	s.cfgMu.RUnlock()
	totalListeners, liveMounts := 0, 0
	for _, snap := range snaps {
		totalListeners += snap.Listeners
		if snap.Active {
			liveMounts++
		}
	}
	totalMounts := len(snaps)
	s.noteListenerPeak(totalListeners)
	uptimeSec := int64(now.Sub(s.startedAt).Seconds())
	if uptimeSec < 0 {
		uptimeSec = 0
	}
	bytesSent := s.bytesSent.Load()
	bandwidth := 0
	if uptimeSec > 0 {
		bandwidth = int(bytesSent * 8 / 1000 / uptimeSec)
	}
	data := statusPageData{
		ServerStart:    s.startedAt.Format(time.RFC1123Z),
		ServerID:       "impnlee Streaming Server/" + appVersion,
		ServerName:     "impnlee Streaming Server",
		Host:           host,
		Admin:          "admin@" + host,
		ServerUptime:   formatDuration(uptimeSec),
		LiveMounts:     liveMounts,
		TotalMounts:    totalMounts,
		TotalListeners: totalListeners,
		ListenerPeak:   int(s.peakListeners.Load()),
		BytesSent:      formatBytes(bytesSent),
		Bandwidth:      bandwidth,
		PlaylistReqs:   s.playlistRequests.Load(),
		SegmentReqs:    s.segRequests.Load(),
		AdminURL:       base + "/admin/",
		StatusURL:      base + "/status.xsl",
		JSONURL:        base + "/status-json.xsl",
		StreamsURL:     base + "/api/streams",
		MetadataURL:    base + "/admin/metadata",
	}
	for _, snap := range snaps {
		if !snap.Active {
			continue
		}
		streamURL := hlsURLFor(r, snap.Path)
		row := statusRow{
			Mount:       snap.Path,
			StreamURL:   streamURL,
			ListenURL:   streamURL + "/index.m3u8",
			ServerName:  snap.Name,
			Description: snap.Description,
			Genre:       snap.StationGenre,
			URL:         snap.StationURL,
			Listeners:   snap.Listeners,
			Peak:        snap.ListenerPeak,
			Title:       snap.Title,
			Bitrate:     (snap.Bitrate + 500) / 1000,
			Codec:       statusFormat(snap),
			Uptime:      formatDuration(int64(now.Sub(snap.StartedAt).Seconds())),
		}
		if snap.StationName != "" {
			row.ServerName = snap.StationName
		}
		if snap.StationDesc != "" {
			row.Description = snap.StationDesc
		}
		data.Rows = append(data.Rows, row)
		for _, l := range snap.ListenerDetails {
			country := l.Country
			if country == "" && lookupCountry {
				country = s.geo.lookup(l.IP).country
			}
			data.ListenerRows = append(data.ListenerRows, statusListenerRow{
				Mount:     snap.Path,
				IP:        maskIP(l.IP),
				Country:   country,
				UserAgent: l.UserAgent,
				Duration:  formatDuration(l.DurationSec),
				Via:       l.Via,
			})
		}
	}
	data.HasRows = len(data.Rows) > 0
	data.HasListeners = len(data.ListenerRows) > 0

	data.JSSnippet = fmt.Sprintf(`// Put this on your site (xfmnaga.impnlee.com, impnlee.com, ...).
const STATUS_URL = %q;

async function updateNowPlaying() {
  try {
    const res = await fetch(STATUS_URL);
    const data = await res.json();
    let source = data.icestats && data.icestats.source;
    if (!source) { document.getElementById('now-playing').textContent = 'Off air'; return; }
    if (Array.isArray(source)) source = source[0]; // or pick the mount you need
    const title = source.title || source.server_name || 'Live stream';
    document.getElementById('now-playing').textContent = title;
  } catch (err) {
    document.getElementById('now-playing').textContent = 'Off air';
  }
}

updateNowPlaying();
setInterval(updateNowPlaying, 10000);`, data.JSONURL)

	data.URLSnippet = fmt.Sprintf(`const STATUS_URL = %q;

async function getStreamUrls() {
  const res = await fetch(STATUS_URL);
  const data = await res.json();
  let source = data.icestats && data.icestats.source;
  if (!source) return null;
  if (Array.isArray(source)) source = source[0]; // or pick the mount you need
  return {
    rawUrl: source.raw_url || source.listenurl, // raw audio: <audio> tags and Icecast players
    hlsUrl: source.hls_url,                    // HLS playlist: Safari, VLC and hls.js
  };
}

getStreamUrls().then((urls) => {
  if (!urls) return;
  console.log('Raw audio:', urls.rawUrl, 'HLS:', urls.hlsUrl);
});`, data.JSONURL)

	data.SampleJSON = fmt.Sprintf(`{
  "icestats": {
    "server_id": "impnlee Streaming Server %s",
    "source": {
      "server_name": "Your station name",
      "title": "Artist - Song title",
      "genre": "Jazz",
      "mount": "/stream",
      "listenurl": "%s/stream",
      "raw_url": "%s/stream",
      "hls_url": "%s/stream/index.m3u8",
      "listeners": 3,
      "bitrate": 128,
      "samplerate": 44100,
      "channels": 2
    }
  }
}`, appVersion, base, base, base)

	defaultMount := "/stream"
	if len(data.Rows) > 0 {
		defaultMount = data.Rows[0].Mount
	}

	data.CurlExample = fmt.Sprintf("curl -s %s", data.JSONURL)

	data.UpdateTitle = fmt.Sprintf(`curl -u source:PASSWORD "%s?mount=%s&mode=updinfo&song=Artist+-+Title"`, data.MetadataURL, defaultMount)

	var buf strings.Builder
	if err := statusPageTmpl.Execute(&buf, data); err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Write([]byte(buf.String()))
}

func statusFormat(snap MountSnapshot) string {
	if snap.Codec == "" {
		return "—"
	}
	if strings.HasPrefix(snap.Profile, "HE") {
		return snap.Profile
	}
	if snap.Profile != "" {
		return snap.Codec + " " + snap.Profile
	}
	return snap.Codec
}

// formatDuration renders seconds as a short uptime like "2d 3h 4m".
func formatDuration(sec int64) string {
	if sec < 0 {
		sec = 0
	}
	d := sec / 86400
	h := (sec % 86400) / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	var parts []string
	if d > 0 {
		parts = append(parts, fmt.Sprintf("%dd", d))
	}
	if h > 0 {
		parts = append(parts, fmt.Sprintf("%dh", h))
	}
	if m > 0 {
		parts = append(parts, fmt.Sprintf("%dm", m))
	}
	if s > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%ds", s))
	}
	return strings.Join(parts, " ")
}

// formatBytes renders a byte count like "12.3 MB".
func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTP"[exp])
}
