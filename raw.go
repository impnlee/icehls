package main

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// icyMetaInt is the number of audio bytes between ICY metadata blocks on the
// raw Icecast-style relay. 16000 bytes is about one second at 128 kbps.
const icyMetaInt = 16000

const (
	// rawSubBuffer holds queued audio frames for one raw listener. When the
	// queue is full, the oldest frames are dropped. A slow mobile listener
	// stays connected and catches up with live audio instead of being cut off.
	// 384 frames is about 9 to 12 seconds for common AAC and MP3 rates.
	rawSubBuffer = 384

	// A new raw listener first gets up to this much recent audio at once,
	// like Icecast burst-on-connect. This gives mobile players a start buffer
	// to absorb network jitter and encoder bitrate changes.
	rawBurstMaxBytes = 64 * 1024
	rawBurstMaxDur   = 6 * time.Second
	rawRingCap       = 512
)

// rawFrame is one encoded audio frame and its playback duration.
type rawFrame struct {
	data []byte
	dur  time.Duration
}

// rawRing keeps the newest raw audio frames for burst-on-connect.
// It is guarded by Mount.mu.
type rawRing struct {
	frames       [rawRingCap]rawFrame
	start, count int
	bytes        int
	dur          time.Duration
}

func (r *rawRing) add(f rawFrame) {
	if f.dur <= 0 {
		f.dur = time.Millisecond
	}
	if r.count == len(r.frames) {
		r.dropOldest()
	}
	r.frames[(r.start+r.count)%len(r.frames)] = f
	r.count++
	r.bytes += len(f.data)
	r.dur += f.dur
	for r.count > 1 && (r.bytes > rawBurstMaxBytes || r.dur > rawBurstMaxDur) {
		r.dropOldest()
	}
}

func (r *rawRing) dropOldest() {
	old := r.frames[r.start]
	r.frames[r.start] = rawFrame{}
	r.start = (r.start + 1) % len(r.frames)
	r.count--
	r.bytes -= len(old.data)
	r.dur -= old.dur
}

func (r *rawRing) snapshot() []rawFrame {
	if r.count == 0 {
		return nil
	}
	out := make([]rawFrame, r.count)
	for i := range out {
		out[i] = r.frames[(r.start+i)%len(r.frames)]
	}
	return out
}

func (r *rawRing) reset() {
	clear(r.frames[:])
	r.start, r.count = 0, 0
	r.bytes, r.dur = 0, 0
}

// rawSub is one listener on the raw Icecast-style relay of a mount. The
// fixed ring and notify channel let the source add frames without blocking,
// while a slow listener skips old audio instead of disconnecting.
type rawSub struct {
	mu     sync.Mutex
	frames []rawFrame
	head   int
	count  int
	closed bool
	notify chan struct{}
}

func newRawSub() *rawSub {
	return &rawSub{
		frames: make([]rawFrame, rawSubBuffer),
		notify: make(chan struct{}, 1),
	}
}

// push appends one frame. If the queue is full, it drops the oldest frame.
func (s *rawSub) push(f rawFrame) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if s.count == len(s.frames) {
		s.frames[s.head] = rawFrame{}
		s.head = (s.head + 1) % len(s.frames)
		s.count--
	}
	s.frames[(s.head+s.count)%len(s.frames)] = f
	s.count++
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *rawSub) pop() (rawFrame, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.count == 0 {
		return rawFrame{}, false
	}
	f := s.frames[s.head]
	s.frames[s.head] = rawFrame{}
	s.head = (s.head + 1) % len(s.frames)
	s.count--
	return f, true
}

func (s *rawSub) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *rawSub) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// rawInfo is the state needed to start a raw listener.
type rawInfo struct {
	codec   string
	bitrate int
	sr      int
	ch      int
	name    string
	desc    string
	genre   string
	url     string
}

func rawContentType(codec string) string {
	if codec == "aac" {
		return "audio/aacp"
	}
	return "audio/mpeg"
}

// closeRawSubsLocked closes every raw listener. The caller holds m.mu.
func (m *Mount) closeRawSubsLocked() {
	for sub := range m.rawSubs {
		delete(m.rawSubs, sub)
		sub.close()
	}
}

func (m *Mount) unsubscribeRaw(sub *rawSub) {
	m.mu.Lock()
	if _, ok := m.rawSubs[sub]; ok {
		delete(m.rawSubs, sub)
		sub.close()
	}
	m.mu.Unlock()
}

// rawInfoLocked builds the raw listener headers. The caller holds m.mu.
func (m *Mount) rawInfoLocked() rawInfo {
	name := m.stationName
	if name == "" {
		name = m.cfg.Name
	}
	return rawInfo{
		codec:   m.codec,
		bitrate: m.bitrate,
		sr:      m.sampleRate,
		ch:      m.channels,
		name:    name,
		desc:    m.stationDesc,
		genre:   m.stationGenre,
		url:     m.stationURL,
	}
}

// rawSnapshot returns the current station info and whether the raw relay is
// ready to serve audio (source live and codec known).
func (m *Mount) rawSnapshot() (rawInfo, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.removed || !m.active || m.codec == "" {
		return rawInfo{}, false
	}
	return m.rawInfoLocked(), true
}

// subscribeRaw waits up to wait for a live source with a known codec, then
// adds a raw listener and returns the station info and the current start
// burst of recent frames.
func (m *Mount) subscribeRaw(ctx context.Context, wait time.Duration) (rawInfo, *rawSub, []rawFrame, bool) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		m.mu.Lock()
		if m.removed || !m.active {
			m.mu.Unlock()
			return rawInfo{}, nil, nil, false
		}
		if m.codec != "" {
			if m.rawSubs == nil {
				m.rawSubs = map[*rawSub]struct{}{}
			}
			sub := newRawSub()
			m.rawSubs[sub] = struct{}{}
			info := m.rawInfoLocked()
			burst := m.rawRing.snapshot()
			m.mu.Unlock()
			return info, sub, burst, true
		}
		ch := m.notify
		m.mu.Unlock()
		select {
		case <-ch:
		case <-timer.C:
			return rawInfo{}, nil, nil, false
		case <-ctx.Done():
			return rawInfo{}, nil, nil, false
		}
	}
}

func setRawCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.Header().Set("Access-Control-Expose-Headers", "icy-metaint, icy-name, icy-description, icy-genre, icy-url, icy-br, icy-pub, ice-audio-info")
}

func setRawHeaders(w http.ResponseWriter, info rawInfo, wantMeta bool) {
	h := w.Header()
	h.Set("Content-Type", rawContentType(info.codec))
	h.Set("Cache-Control", "no-cache, no-store")
	h.Set("Pragma", "no-cache")
	h.Set("icy-pub", "1")
	h.Set("icy-br", strconv.Itoa((info.bitrate+500)/1000))
	if info.name != "" {
		h.Set("icy-name", info.name)
	}
	if info.desc != "" {
		h.Set("icy-description", info.desc)
	}
	if info.genre != "" {
		h.Set("icy-genre", info.genre)
	}
	if info.url != "" {
		h.Set("icy-url", info.url)
	}
	if info.sr > 0 || info.bitrate > 0 || info.ch > 0 {
		h.Set("ice-audio-info", "ice-samplerate="+strconv.Itoa(info.sr)+
			";ice-bitrate="+strconv.Itoa((info.bitrate+500)/1000)+
			";ice-channels="+strconv.Itoa(info.ch))
	}
	if wantMeta {
		h.Set("icy-metaint", strconv.Itoa(icyMetaInt))
	}
}

func wantsIcyMetadata(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get("Icy-MetaData")) == "1"
}

// icyMetaBlock builds one ICY metadata block: a length byte (in 16-byte
// units) followed by the padded StreamTitle string. An empty title gives a
// single zero length byte.
func icyMetaBlock(title string) []byte {
	meta := ""
	if title != "" {
		safe := strings.ReplaceAll(title, "'", "\u2019")
		meta = "StreamTitle='" + safe + "';StreamUrl='';"
	}
	// SetTitle caps the title at 500 runes, so the block always fits the
	// protocol limit of 255 * 16 bytes.
	blocks := (len(meta) + 15) / 16
	buf := make([]byte, 1+blocks*16)
	buf[0] = byte(blocks)
	copy(buf[1:], meta)
	return buf
}

// handleRawStream serves the Icecast-style raw audio relay for a mount. The
// audio frames are passed through unchanged. A new listener gets a burst of
// recent audio for its start buffer, then live frames. If the client sends
// Icy-MetaData: 1, ICY metadata blocks with the current StreamTitle are mixed
// in every icyMetaInt bytes.
func (s *Server) handleRawStream(w http.ResponseWriter, r *http.Request, m *Mount) {
	setRawCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	wantMeta := wantsIcyMetadata(r)

	if r.Method == http.MethodHead {
		info, ok := m.rawSnapshot()
		if !ok {
			w.Header().Set("Retry-After", "2")
			http.Error(w, "stream is not live", http.StatusServiceUnavailable)
			return
		}
		setRawHeaders(w, info, wantMeta)
		w.WriteHeader(http.StatusOK)
		return
	}

	info, sub, burst, ok := m.subscribeRaw(r.Context(), 3*time.Second)
	if !ok {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "stream is not live", http.StatusServiceUnavailable)
		return
	}
	defer m.unsubscribeRaw(sub)

	setRawHeaders(w, info, wantMeta)
	// Raw streams are long lived, so clear the server write timeout. The
	// write helper below sets its own short deadline when it needs one.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	ident := s.listenerIdentityFromRequest(r)
	m.addRaw(ident)
	defer m.removeRaw(ident.key)
	lastTouch := time.Now()

	metaInt := 0
	if wantMeta {
		metaInt = icyMetaInt
	}
	since := 0
	needFlush := false
	var writeDeadline time.Time
	ensureDeadline := func(now time.Time) {
		// Refresh the 30 s write deadline only when it is near, not on every
		// frame. This gives slow mobile links time to recover from a stall,
		// while a dead listener still fails within about 30 s.
		if now.Add(20 * time.Second).After(writeDeadline) {
			writeDeadline = now.Add(30 * time.Second)
			_ = rc.SetWriteDeadline(writeDeadline)
		}
	}
	// Let net/http buffer small writes, and flush at least every 100 ms and at
	// each ICY metadata block. Latency stays low, but a raw listener no longer
	// wakes the network on every audio frame.
	write := func(p []byte) error {
		ensureDeadline(time.Now())
		n, err := w.Write(p)
		if n > 0 {
			m.noteSent(int64(n))
		}
		return err
	}
	flush := func() error {
		if flusher == nil {
			return nil
		}
		ensureDeadline(time.Now())
		flusher.Flush()
		return nil
	}
	writeFrameData := func(data []byte) error {
		if metaInt == 0 {
			if err := write(data); err != nil {
				return err
			}
		} else {
			for len(data) > 0 {
				room := metaInt - since
				chunk := data
				if len(chunk) > room {
					chunk = chunk[:room]
				}
				if err := write(chunk); err != nil {
					return err
				}
				since += len(chunk)
				data = data[len(chunk):]
				if since == metaInt {
					if err := write(m.currentMetaBlock()); err != nil {
						return err
					}
					since = 0
					needFlush = true
				}
			}
		}
		needFlush = true
		return nil
	}
	lastFlush := time.Now()

	// Burst-on-connect: send the recent audio now, so the player has a buffer
	// before the live frames start.
	if len(burst) > 0 {
		for _, f := range burst {
			if err := writeFrameData(f.data); err != nil {
				return
			}
		}
		if err := flush(); err != nil {
			return
		}
		lastFlush = time.Now()
		needFlush = false
	}

	for {
		if frame, ok := sub.pop(); ok {
			if err := writeFrameData(frame.data); err != nil {
				return
			}
			now := time.Now()
			if needFlush && now.Sub(lastFlush) >= 100*time.Millisecond {
				if err := flush(); err != nil {
					return
				}
				lastFlush = now
				needFlush = false
			}
			if now.Sub(lastTouch) >= time.Second {
				m.touchRaw(ident.key)
				lastTouch = now
			}
			continue
		}
		if sub.isClosed() {
			_ = flush()
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-sub.notify:
		}
	}
}
