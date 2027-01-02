package main

import (
	"bytes"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// isPageRequest reports whether the request comes from a browser page load
// (navigation or frame), not from an audio element or an Icecast player.
func isPageRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	// ?raw=1 always returns the raw stream. The player page uses it for its
	// raw audio link, and apps can use it when they need raw audio in a WebView.
	// ?playlist=1 shows the playlist text instead of the player page.
	if r.URL.Query().Get("raw") == "1" || r.URL.Query().Get("playlist") == "1" {
		return false
	}
	// Modern browsers send Sec-Fetch-Dest. Older browsers do not, so use the
	// Accept header: page loads ask for text/html first, audio players do not.
	if dest := r.Header.Get("Sec-Fetch-Dest"); dest != "" {
		return dest == "document" || dest == "iframe" || dest == "frame"
	}
	accept := strings.ToLower(strings.TrimSpace(r.Header.Get("Accept")))
	return strings.HasPrefix(accept, "text/html")
}

type playerPageData struct {
	Name        string
	Description string
	Title       string
	Active      bool
	Mount       string
	HLSURL      string
	PlaylistURL string
	RawURL      string
	StatusURL   string
	HLSJS       string
}

var playerPageTmpl = template.Must(template.New("player").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="dark">
<title>{{.Name}}</title>
<style>
  * { box-sizing: border-box; }
  body {
    margin: 0;
    min-height: 100vh;
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 24px;
    background: radial-gradient(circle at top, #17222f 0%, #0b0f14 62%);
    color: #e8eef5;
    font-family: system-ui, -apple-system, "Segoe UI", Roboto, sans-serif;
  }
  .player {
    width: 100%;
    max-width: 520px;
    padding: 28px;
    border-radius: 18px;
    background: #131a22;
    border: 1px solid #223041;
    box-shadow: 0 18px 50px rgba(0, 0, 0, .45);
  }
  .live {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0 0 12px;
    font-size: .8rem;
    letter-spacing: .08em;
    text-transform: uppercase;
    color: #9fb2c6;
  }
  .dot {
    width: 9px;
    height: 9px;
    border-radius: 50%;
    background: #64748b;
  }
  .dot.on {
    background: #22c55e;
    box-shadow: 0 0 0 4px rgba(34, 197, 94, .18);
  }
  h1 {
    margin: 0 0 8px;
    font-size: 1.55rem;
    line-height: 1.2;
  }
  .desc {
    margin: 0 0 20px;
    color: #9fb2c6;
    line-height: 1.45;
  }
  .desc:empty { display: none; }
  .now {
    margin: 0 0 16px;
    padding: 12px 14px;
    border-radius: 12px;
    background: #0e141b;
    border: 1px solid #1d2a38;
    line-height: 1.4;
  }
  .now .label {
    display: block;
    margin-bottom: 2px;
    font-size: .72rem;
    letter-spacing: .08em;
    text-transform: uppercase;
    color: #9fb2c6;
  }
  #nowPlaying { color: #f1f5f9; font-weight: 600; }
  audio {
    width: 100%;
    margin: 0 0 14px;
    accent-color: #22c55e;
  }
  .play {
    width: 100%;
    margin: 0 0 14px;
    padding: 13px 18px;
    border: 0;
    border-radius: 12px;
    background: #22c55e;
    color: #052e16;
    font: inherit;
    font-weight: 700;
    cursor: pointer;
  }
  .play:hover { background: #4ade80; }
  .status {
    margin: 0 0 12px;
    min-height: 1.3em;
    color: #cbd5e1;
    font-size: .92rem;
  }
  .links {
    margin: 0 0 12px;
    color: #64748b;
    font-size: .88rem;
  }
  .links a { color: #7dd3fc; text-decoration: none; }
  .links a:hover { text-decoration: underline; }
  .note {
    margin: 0;
    color: #7c8ea3;
    font-size: .8rem;
    line-height: 1.45;
  }
</style>
</head>
<body data-mount="{{.Mount}}" data-hls="{{.HLSURL}}" data-raw="{{.RawURL}}" data-status="{{.StatusURL}}" data-hlsjs="{{.HLSJS}}">
<main class="player">
  <p class="live"><span class="dot{{if .Active}} on{{end}}" id="liveDot"></span><span id="liveText">{{if .Active}}Live{{else}}Off air{{end}}</span></p>
  <h1>{{.Name}}</h1>
  <p class="desc">{{.Description}}</p>
  <p class="now"><span class="label">Now playing</span><span id="nowPlaying">{{if .Title}}{{.Title}}{{else}}Live stream{{end}}</span></p>
  <audio id="audio" controls playsinline preload="none"></audio>
  <button id="playBtn" class="play" type="button" hidden>Play stream</button>
  <p id="status" class="status" role="status" aria-live="polite">Connecting to HLS…</p>
  <p class="links">
    <a href="{{.PlaylistURL}}">HLS playlist</a> &middot;
    <a href="{{.RawURL}}">Raw audio stream</a> &middot;
    <a href="/status.xsl">Status</a>
  </p>
  <p class="note">This page tries HLS first. If HLS fails or does not start in 8 seconds, it switches to the raw audio stream.</p>
</main>
<script>
(function () {
  'use strict';
  var body = document.body;
  var audio = document.getElementById('audio');
  var statusEl = document.getElementById('status');
  var playBtn = document.getElementById('playBtn');
  var liveDot = document.getElementById('liveDot');
  var liveText = document.getElementById('liveText');
  var nowEl = document.getElementById('nowPlaying');
  var MOUNT = body.dataset.mount;
  var HLS_URL = body.dataset.hls;
  var RAW_URL = body.dataset.raw;
  var STATUS_URL = body.dataset.status;
  var HLSJS_URL = body.dataset.hlsjs;
  var STARTUP_TIMEOUT_MS = 8000;

  var mode = 'hls';          // 'hls' or 'raw'
  var hls = null;
  var startupTimer = null;
  var attempt = 0;
  var started = false;
  var fallbackReason = '';
  var hlsScriptPromise = null;

  function setStatus(text) {
    statusEl.textContent = text;
  }

  function clearStartupTimer() {
    if (startupTimer !== null) {
      clearTimeout(startupTimer);
      startupTimer = null;
    }
  }

  function armStartupTimer(myAttempt) {
    clearStartupTimer();
    startupTimer = setTimeout(function () {
      startupTimer = null;
      if (myAttempt !== attempt || started || mode !== 'hls') return;
      fallbackToRaw('HLS did not start in 8 seconds');
    }, STARTUP_TIMEOUT_MS);
  }

  function destroyHls() {
    if (hls) {
      try { hls.destroy(); } catch (e) {}
      hls = null;
    }
  }

  function showPlayButton(message) {
    clearStartupTimer();
    setStatus(message);
    playBtn.hidden = false;
  }

  function onStarted() {
    started = true;
    clearStartupTimer();
    playBtn.hidden = true;
    if (mode === 'hls') {
      setStatus('Playing HLS.');
    } else if (fallbackReason) {
      setStatus('Playing raw audio. ' + fallbackReason + '.');
    } else {
      setStatus('Playing raw audio.');
    }
  }

  function playHLS() {
    started = false;
    var myAttempt = attempt;
    var p;
    try {
      p = audio.play();
    } catch (err) {
      onHLSPlayError(err);
      return;
    }
    if (p && typeof p.then === 'function') {
      p.catch(function (err) {
        if (myAttempt !== attempt) return;
        onHLSPlayError(err);
      });
    }
    armStartupTimer(myAttempt);
  }

  function onHLSPlayError(err) {
    if (err && err.name === 'NotAllowedError') {
      showPlayButton('Press play to listen.');
      return;
    }
    if (mode === 'hls') {
      fallbackToRaw('HLS playback failed');
    }
  }

  function startRawPlayback() {
    var p;
    try {
      p = audio.play();
    } catch (err) {
      onRawPlayError(err);
      return;
    }
    if (p && typeof p.then === 'function') {
      p.catch(onRawPlayError);
    }
  }

  function onRawPlayError(err) {
    if (err && err.name === 'NotAllowedError') {
      showPlayButton('Press play to listen.');
      return;
    }
    if (mode === 'raw') {
      showPlayButton('Could not play the raw stream. Press play to try again.');
    }
  }

  function fallbackToRaw(reason) {
    if (mode === 'raw') return;
    mode = 'raw';
    attempt++;
    clearStartupTimer();
    destroyHls();
    started = false;
    fallbackReason = reason;
    setStatus('HLS unavailable. Switching to raw audio…');
    playBtn.hidden = true;
    audio.src = RAW_URL;
    audio.load();
    startRawPlayback();
  }

  function loadHlsJs(done) {
    if (window.Hls) {
      done(null);
      return;
    }
    if (!hlsScriptPromise) {
      hlsScriptPromise = new Promise(function (resolve, reject) {
        var timer = setTimeout(function () {
          reject(new Error('hls.js load timed out'));
        }, STARTUP_TIMEOUT_MS);
        var s = document.createElement('script');
        s.src = HLSJS_URL;
        s.async = true;
        s.onload = function () { clearTimeout(timer); resolve(); };
        s.onerror = function () { clearTimeout(timer); reject(new Error('could not load hls.js')); };
        document.head.appendChild(s);
      });
    }
    hlsScriptPromise.then(
      function () { done(null); },
      function () { done(new Error('could not load hls.js')); }
    );
  }

  function startHLS() {
    mode = 'hls';
    started = false;
    attempt++;
    var myAttempt = attempt;
    clearStartupTimer();
    destroyHls();
    setStatus('Connecting to HLS…');

    var nativeHLS = !!(audio.canPlayType('application/vnd.apple.mpegurl') || audio.canPlayType('application/x-mpegURL'));
    // iPhone and iPad Safari play HLS natively but have no Media Source
    // Extensions. Use the browser player there without loading hls.js.
    if (nativeHLS && !window.MediaSource) {
      audio.src = HLS_URL;
      audio.load();
      playHLS();
      return;
    }
    if (!nativeHLS && !window.MediaSource) {
      fallbackToRaw('HLS is not supported in this browser');
      return;
    }

    loadHlsJs(function (err) {
      if (myAttempt !== attempt || mode !== 'hls') return;
      if (!err && window.Hls && Hls.isSupported()) {
        hls = new Hls();
        hls.on(Hls.Events.ERROR, function (_, data) {
          if (myAttempt !== attempt || mode !== 'hls') return;
          if (!data || !data.fatal) return;
          fallbackToRaw('HLS playback error');
        });
        hls.attachMedia(audio);
        hls.loadSource(HLS_URL);
        playHLS();
        return;
      }
      if (nativeHLS) {
        audio.src = HLS_URL;
        audio.load();
        playHLS();
        return;
      }
      fallbackToRaw(err ? 'Could not load the HLS player' : 'HLS is not supported in this browser');
    });
  }

  audio.addEventListener('playing', onStarted);

  audio.addEventListener('error', function () {
    var src = audio.getAttribute('src') || '';
    if (mode === 'hls' && src === HLS_URL) {
      fallbackToRaw('HLS playback failed');
    } else if (mode === 'raw' && src === RAW_URL) {
      showPlayButton('The raw stream stopped. Press play to try again.');
    }
  });

  playBtn.addEventListener('click', function () {
    playBtn.hidden = true;
    if (mode === 'raw') {
      startRawPlayback();
      return;
    }
    // Autoplay was blocked. The HLS source is ready, so try again now and
    // start the 8 second startup timer from this click.
    playHLS();
  });

  function updateNowPlaying() {
    if (!window.fetch || document.hidden) return;
    fetch(STATUS_URL, { cache: 'no-store' })
      .then(function (res) { return res.ok ? res.json() : null; })
      .then(function (data) {
        var stats = data && data.icestats;
        var source = stats && stats.source;
        if (Array.isArray(source)) {
          source = source.filter(function (s) { return s.mount === MOUNT; })[0] || null;
        }
        if (source) {
          liveDot.classList.add('on');
          liveText.textContent = 'Live';
          if (source.title) nowEl.textContent = source.title;
          else if (source.server_name) nowEl.textContent = source.server_name;
        } else {
          liveDot.classList.remove('on');
          liveText.textContent = 'Off air';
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

// handlePlayerPage serves a small browser player for the mount. It tries HLS
// first and falls back to the raw audio stream on a fatal error or after 8
// seconds without playback. Non-browser requests keep the raw stream.
func (s *Server) handlePlayerPage(w http.ResponseWriter, r *http.Request, m *Mount) {
	snap := m.snapshot(time.Now())
	name := snap.StationName
	if name == "" {
		name = snap.Name
	}
	desc := snap.StationDesc
	if desc == "" {
		desc = snap.Description
	}
	rawURL := snap.Path
	data := playerPageData{
		Name:        name,
		Description: desc,
		Title:       snap.Title,
		Active:      snap.Active,
		Mount:       snap.Path,
		HLSURL:      rawURL + "/index.m3u8",
		PlaylistURL: rawURL + "/index.m3u8?playlist=1",
		RawURL:      rawURL + "?raw=1",
		StatusURL:   "/status-json.xsl?mount=" + url.QueryEscape(snap.Path),
		HLSJS:       "/admin/hls.min.js?v=" + appVersion,
	}
	var buf bytes.Buffer
	if err := playerPageTmpl.Execute(&buf, data); err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Vary", "Accept")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Write(buf.Bytes())
}
