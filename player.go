package main

import (
	"html/template"
	"net/http"
	"net/url"
)

// isPageRequest reports whether the request comes from a browser page load and
// should get the player page instead of raw audio. Browsers send
// Sec-Fetch-Dest on navigation; Accept is the fallback for older clients.
func isPageRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	// ?raw=1 always returns the raw stream. The player page uses it for its
	// raw audio link, and apps can use it when they need raw audio in a WebView.
	if r.URL.Query().Get("raw") == "1" {
		return false
	}
	// Modern browsers send Sec-Fetch-Dest. Older browsers do not, so use the
	// Accept header: page loads ask for text/html first, audio players do not.
	if dest := r.Header.Get("Sec-Fetch-Dest"); dest != "" {
		switch dest {
		case "document", "iframe", "frame":
			return true
		default:
			return false
		}
	}
	accept := r.Header.Get("Accept")
	return accept == "text/html" || len(accept) > 9 && accept[:9] == "text/html"
}

type playerPageData struct {
	Mount       string
	Title       string
	Active      bool
	HLSURL      string
	RawURL      string
	StatusURL   string
	HLSJS       string
	TrackTitle  string
	Artist      string
	StationName string
}

var playerPageTmpl = template.Must(template.New("player").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{if .Title}}{{.Title}}{{else}}{{.Mount}}{{end}} — IceHLS</title>
<meta name="color-scheme" content="dark">
<meta name="theme-color" content="#0a0e14">
<style>
:root{color-scheme:dark;--bg:#0a0e14;--panel:#121821;--line:#232c3a;--text:#e6edf3;--muted:#8b98a9;--accent:#4fd1c5;--warn:#f6ad55}
*{box-sizing:border-box}
html,body{margin:0;min-height:100%}
body{background:radial-gradient(900px 500px at 50% -120px,#16303a 0,var(--bg) 62%);color:var(--text);font:16px/1.5 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,Helvetica,Arial,sans-serif;display:flex;align-items:center;justify-content:center;padding:24px 16px}
main{width:100%;max-width:460px;background:var(--panel);border:1px solid var(--line);border-radius:18px;padding:28px 22px 22px;box-shadow:0 18px 50px rgba(0,0,0,.35)}
.eyebrow{font-size:11px;letter-spacing:.16em;text-transform:uppercase;color:var(--muted);margin:0 0 8px}
h1{font-size:24px;line-height:1.2;margin:0 0 6px;word-break:break-word}
.sub{color:var(--muted);font-size:14px;margin:0 0 20px;min-height:21px;word-break:break-word}
.state{display:inline-flex;align-items:center;gap:8px;font-size:13px;color:var(--muted);margin:0 0 18px}
.dot{width:8px;height:8px;border-radius:50%;background:#5a6575;flex:none}
.state.live .dot{background:var(--accent);box-shadow:0 0 0 4px rgba(79,209,197,.14)}
.state.live{color:var(--text)}
audio{width:100%;margin:0 0 16px;display:block;border-radius:12px;background:#0b1017}
.msg{min-height:21px;font-size:13px;color:var(--muted);margin:0 0 16px;word-break:break-word}
.msg.err{color:var(--warn)}
.links{display:flex;flex-wrap:wrap;gap:8px}
.links a{flex:1 1 auto;text-align:center;text-decoration:none;color:var(--text);background:#18212d;border:1px solid var(--line);border-radius:10px;padding:10px 12px;font-size:13px;font-weight:600}
.links a.primary{background:#143a3a;border-color:#245b5b;color:#b9f3ee}
.links a:hover{border-color:#3a4a60}
@media (max-width:420px){main{padding:22px 16px 18px;border-radius:14px}h1{font-size:21px}}
</style>
</head>
<body>
<main>
  <p class="eyebrow">IceHLS stream</p>
  <h1 id="title">{{if .TrackTitle}}{{.TrackTitle}}{{else}}{{if .Title}}{{.Title}}{{else}}{{.Mount}}{{end}}{{end}}</h1>
  <p class="sub" id="sub">{{if .Artist}}{{.Artist}}{{else}}{{if .StationName}}{{.StationName}}{{else}}Listening on {{.Mount}}{{end}}{{end}}</p>
  <p class="state{{if .Active}} live{{end}}" id="state"><span class="dot"></span><span id="stateText">{{if .Active}}Live now{{else}}Stream is offline{{end}}</span></p>
  <audio id="audio" controls preload="none" playsinline src="{{.HLSURL}}"></audio>
  <p class="msg" id="msg">{{if .Active}}Tap play to start the stream.{{else}}The player will retry when the stream starts.{{end}}</p>
  <div class="links">
    <a class="primary" href="{{.RawURL}}">Raw audio stream</a>
    {{if .HLSURL}}<a href="{{.HLSURL}}">HLS playlist</a>{{end}}
  </div>
</main>
<script>
(function () {
  var HLS_URL = {{.HLSURL}};
  var RAW_URL = {{.RawURL}};
  var STATUS_URL = {{.StatusURL}};
  var stateEl = document.getElementById('state');
  var stateText = document.getElementById('stateText');
  var msgEl = document.getElementById('msg');
  var titleEl = document.getElementById('title');
  var subEl = document.getElementById('sub');
  var audio = document.getElementById('audio');
  var hls = null;
  var started = false;
  var mode = 'hls';
  var rawTimer = null;
  var retryTimer = null;
  var stallTimer = null;
  var scriptTimer = null;

  function setMsg(text, err) {
    msgEl.textContent = text;
    msgEl.className = err ? 'msg err' : 'msg';
  }

  function hlsSupported() {
    if (!window.MediaSource) return false;
    return !!(window.MediaSource && (window.MediaSource.isTypeSupported('audio/mpegurl') || window.MediaSource.isTypeSupported('application/vnd.apple.mpegurl') || window.MediaSource.isTypeSupported('audio/aac') || window.MediaSource.isTypeSupported('audio/mp4; codecs="mp4a.40.2"') || window.MediaSource.isTypeSupported('audio/mp4; codecs="mp4a.40.5"')));
  }

  function canNativeHLS() {
    return !!(audio.canPlayType && (audio.canPlayType('application/vnd.apple.mpegurl') || audio.canPlayType('audio/mpegurl')));
  }

  function useRaw(reason) {
    if (mode === 'raw') return;
    mode = 'raw';
    stopStall();
    if (hls) { try { hls.destroy(); } catch (e) {} hls = null; }
    stage('loading');
    setMsg(reason || 'Switching to the raw audio stream...', false);
    var t = Date.now();
    audio.src = RAW_URL;
    audio.load();
    var p = audio.play();
    if (p && p.catch) {
      p.then(function () {
        if (Date.now() - t < 1200) return;
        if (mode === 'raw' && audio.paused) setMsg('Tap play to start the raw stream.', false);
      }).catch(function () {
        if (Date.now() - t < 1500) return;
        if (mode === 'raw' && !started) setMsg('Tap play to start the stream.', false);
      });
    }
  }

  function stage(s) {
    if (s === 'playing') {
      setMsg('Playing.', false);
      return;
    }
    if (s === 'loading') {
      setMsg('Loading stream...', false);
      return;
    }
    if (s === 'error') {
      setMsg(mode === 'hls' ? 'Trying the raw audio stream...' : 'The stream is not available right now.', true);
    }
  }

  function stopStall() {
    if (stallTimer) { clearTimeout(stallTimer); stallTimer = null; }
  }

  function armStall() {
    stopStall();
    stallTimer = setTimeout(function () {
      if (mode !== 'hls' || started) return;
      if (hls && hls.bufferedAmount > 0) return;
      hlsFail('HLS took too long to start.');
    }, 8000);
  }

  function hlsFail(reason) {
    if (mode !== 'hls') return;
    useRaw(reason || 'HLS playback failed.');
  }

  function loadHlsScript(cb) {
    if (window.Hls) { cb(true); return; }
    var s = document.createElement('script');
    var done = false;
    function finish(ok) {
      if (done) return;
      done = true;
      if (scriptTimer) { clearTimeout(scriptTimer); scriptTimer = null; }
      cb(ok && window.Hls);
    }
    s.src = {{.HLSJS}};
    s.async = true;
    s.onload = function () { finish(true); };
    s.onerror = function () { finish(false); };
    scriptTimer = setTimeout(function () { finish(false); }, 8000);
    document.head.appendChild(s);
  }

  function loadNative(done) {
    var finished = false;
    function finish(ok) { if (finished) return; finished = true; done(ok); }
    audio.addEventListener('loadedmetadata', function () { finish(true); }, { once: true });
    audio.addEventListener('error', function () { finish(false); }, { once: true });
    audio.src = HLS_URL;
    audio.load();
    var p = audio.play();
    if (p && p.catch) {
      p.catch(function (err) {
        if (err && err.name === 'AbortError') return;
        if (err && err.name === 'NotAllowedError') { finish(true); return; }
        finish(false);
      });
    }
  }

  function startHLS() {
    started = false;
    mode = 'hls';
    setMsg('Loading stream...', false);
    if (canNativeHLS() && !window.MediaSource) {
      loadNative(function (ok) {
        if (ok) { armStall(); return; }
        hlsFail('Native HLS failed.');
      });
      return;
    }
    if (!hlsSupported() || !window.Hls) {
      useRaw(RAW_URL ? null : 'HLS is not available in this browser.');
      return;
    }
    if (window.Hls.isSupported && !window.Hls.isSupported()) {
      useRaw('HLS is not supported in this browser.');
      return;
    }
    if (hls) { try { hls.destroy(); } catch (e) {} }
    hls = new window.Hls({ lowLatencyMode: false, backBufferLength: 12, maxBufferLength: 8, maxMaxBufferLength: 16, manifestLoadingTimeOut: 6000, manifestLoadingMaxRetry: 1, levelLoadingTimeOut: 6000, fragLoadingTimeOut: 8000, fragLoadingMaxRetry: 2 });
    hls.on(window.Hls.Events.MANIFEST_PARSED, function () {
      if (mode !== 'hls') return;
      armStall();
      var p = audio.play();
      if (p && p.catch) {
        p.catch(function (err) {
          if (err && err.name === 'NotAllowedError') { stopStall(); setMsg('Tap play to start the stream.', false); return; }
          if (err && err.name === 'AbortError') return;
          hlsFail('Playback could not start.');
        });
      }
    });
    hls.on(window.Hls.Events.ERROR, function (_, data) {
      if (!data || !data.fatal) return;
      hlsFail('HLS playback failed.');
    });
    hls.loadSource(HLS_URL);
    hls.attachMedia(audio);
  }

  audio.addEventListener('playing', function () {
    started = true;
    stopStall();
    setMsg('Playing.', false);
  });
  audio.addEventListener('waiting', function () {
    if (started) setMsg('Buffering...', false);
  });
  audio.addEventListener('error', function () {
    if (audio.getAttribute('src') === RAW_URL) {
      setMsg('The raw stream is not available right now.', true);
      return;
    }
    hlsFail('Audio playback failed.');
  });
  audio.addEventListener('ended', function () {
    if (mode !== 'hls') return;
    hlsFail('HLS playback ended.');
  });

  if (!window.fetch) return;
  finishPoll();

  function finishPoll() {
    fetch(STATUS_URL, { cache: 'no-store' })
      .then(function (res) { return res.ok ? res.json() : null; })
      .then(function (data) {
        if (!data) return;
        var src = data.icestats && data.icestats.source;
        if (Array.isArray(src)) src = src[0];
        if (!src) {
          stateEl.className = 'state';
          stateText.textContent = 'Stream is offline';
          return;
        }
        var live = src.listeners !== undefined ? Number(src.listeners) >= 0 && src.stream_url !== undefined : false;
        stateEl.className = live ? 'state live' : 'state';
        stateText.textContent = live ? 'Live now' : 'Stream is offline';
        if (src.title) {
          titleEl.textContent = src.title;
          subEl.textContent = src.artist || '';
        } else if (src.server_name) {
          subEl.textContent = src.server_name;
        }
      })
      .catch(function () {});
  }

  function updateNowPlaying() {
    if (!window.fetch || document.hidden) return;
    fetch(STATUS_URL, { cache: 'no-store' })
      .then(function (res) { return res.ok ? res.json() : null; })
      .then(function (data) {
        if (!data) return;
        var src = data.icestats && data.icestats.source;
        if (Array.isArray(src)) src = src[0];
        if (!src) return;
        if (src.title) {
          titleEl.textContent = src.title;
          subEl.textContent = src.artist || '';
        }
      })
      .catch(function () {});
  }

  document.addEventListener('visibilitychange', function () {
    if (!document.hidden) updateNowPlaying();
  });

  startHLS();
  updateNowPlaying();
  setInterval(updateNowPlaying, 10000);
})();
</script>
</body>
</html>
`))

// handlePlayerPage serves a small audio player for browser page loads. It uses
// the same HLS playlist as other HLS players.
func (s *Server) handlePlayerPage(w http.ResponseWriter, r *http.Request, m *Mount) {
	snap := m.snapshot(timeNow())
	base := "/" + snap.Path
	rawURL := strings.TrimSuffix(r.URL.Path, "/")
	rawURL = "/" + strings.TrimPrefix(rawURL, "/")
	data := playerPageData{
		Mount:       base,
		Title:       snap.Title,
		Active:      snap.Active,
		Mount:       snap.Path,
		HLSURL:      rawURL + "/index.m3u8",
		RawURL:      rawURL + "?raw=1",
		StatusURL:   "/status-json.xsl?mount=" + url.QueryEscape(snap.Path),
		HLSJS:       "/admin/hls.min.js?v=" + appVersion,
		TrackTitle:  snap.Title,
		Artist:      snap.Artist,
		StationName: snap.StationName,
	}
	var buf bytes.Buffer
	if err := playerPageTmpl.Execute(&buf, data); err != nil {
		s.log.Printf("player page: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(buf.Bytes())
}
