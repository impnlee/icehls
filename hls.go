package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// AudioFrame is one encoded audio frame from an Icecast source.
type AudioFrame struct {
	Data       []byte
	Samples    int
	SampleRate int
	Bitrate    int
	Channels   int
	Codec      string // "mp3" or "aac"
	Profile    string // AAC profile: "Main", "LC", "SSR" or "LTP"
}

// Segment is one finished HLS media segment (MPEG-TS).
type Segment struct {
	Seq           uint64
	Name          string
	Duration      float64
	StartTime     time.Time // wall-clock start of the segment (program date time)
	Discontinuity bool
	Data          []byte
}

// StationInfo is source metadata sent as ICY / Ice headers at connect.
type StationInfo struct {
	Name        string
	Description string
	Genre       string
	URL         string
	Title       string
}

const (
	listenerTTL        = 15 * time.Second
	listenerPruneEvery = 2 * time.Second // prune stale listeners at most this often
	listenerTouchEvery = 2 * time.Second // update a listener at most this often

	// bitrateWindow is the averaging time for the reported stream bitrate.
	// Encoder bitrate often changes from frame to frame (VBR). A steady
	// average keeps player buffer estimates and status output stable.
	bitrateWindow = 3.0 // seconds

	// segmentGracePeriod keeps trimmed segments available for a short time.
	// A player with a just-fetched playlist can still request the old first
	// segment after the next segment moves the playlist window.
	segmentGracePeriod = 5 * time.Second
)

// PTS of the first frame after a source connects (10 seconds).
const ptsBase = 10 * 90000

// Mount holds the live state of one Icecast mount point: the active source,
// the sliding window of segments and the listener counter.
type Mount struct {
	mu           sync.Mutex
	cfg          MountConfig
	segDuration  float64
	playlistSize int
	removed      bool

	active     bool
	codec      string
	profile    string
	bitrate    int
	sampleRate int
	channels   int
	source     string
	startedAt  time.Time

	stationName  string
	stationDesc  string
	stationGenre string
	stationURL   string
	title        atomic.Value // string; read without taking mu on the raw relay
	metaBlock    atomic.Value // []byte; cached ICY metadata block for the title

	segments    []Segment
	trimmed     []trimmedSegment
	nextSeq     uint64
	discSeq     uint64
	pendingDisc bool

	cur      []byte
	curDur   float64
	curPTS   int64
	curDisc  bool
	curStart time.Time
	mux      *TSMuxer

	// plCache is the rendered playlist. It is rebuilt only when the segment
	// window changes, and is never modified after it is built.
	plCache []byte

	// rawSubs holds active listeners on the raw Icecast-style relay.
	// rawRing keeps recent frames for burst-on-connect, and bitBytes and
	// bitDur average the reported bitrate. All are guarded by mu.
	rawSubs  map[*rawSub]struct{}
	rawRing  rawRing
	bitBytes int64
	bitDur   float64

	// Listener state has its own lock so that frequent HLS requests do not
	// wait for segment muxing (and the other way around).
	lm        sync.Mutex
	listeners map[listenerKey]*listenerRecord
	peak      int
	lastPrune time.Time

	bytesSent atomic.Int64
	notify    chan struct{}
}

func clampHLS(h HLSConfig) (float64, int) {
	d := h.SegmentDuration
	if d < 1 {
		d = 1
	}
	if d > 15 {
		d = 15
	}
	n := h.PlaylistSize
	if n < 3 {
		n = 3
	}
	if n > 30 {
		n = 30
	}
	return d, n
}

func newMount(cfg MountConfig, h HLSConfig) *Mount {
	d, n := clampHLS(h)
	m := &Mount{
		cfg:          cfg,
		segDuration:  d,
		playlistSize: n,
		listeners:    map[listenerKey]*listenerRecord{},
		notify:       make(chan struct{}),
	}
	m.title.Store("")
	m.metaBlock.Store(icyMetaBlock(""))
	return m
}

func (m *Mount) update(cfg MountConfig, h HLSConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg = cfg
	m.segDuration, m.playlistSize = clampHLS(h)
	m.trimLocked()
}

func (m *Mount) retire() {
	m.mu.Lock()
	m.removed = true
	m.active = false
	m.closeRawSubsLocked()
	m.broadcastLocked()
	m.mu.Unlock()
}

func (m *Mount) broadcastLocked() {
	close(m.notify)
	m.notify = make(chan struct{})
}

// StartSource marks the mount live. Only one source can push at a time.
func (m *Mount) StartSource(codec, remote string, station StationInfo) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.removed {
		return errors.New("mount point was removed")
	}
	if m.active {
		return errors.New("mount point is already in use")
	}
	m.active = true
	m.codec = codec
	m.profile = ""
	m.bitrate = 0
	m.sampleRate = 0
	m.channels = 0
	m.source = remote
	m.startedAt = time.Now()
	m.stationName = truncateText(station.Name, 200)
	m.stationDesc = truncateText(station.Description, 500)
	m.stationGenre = truncateText(station.Genre, 200)
	m.stationURL = truncateText(station.URL, 500)
	title := truncateText(station.Title, 500)
	m.title.Store(title)
	m.metaBlock.Store(icyMetaBlock(title))
	m.rawRing.reset()
	m.bitBytes, m.bitDur = 0, 0
	m.lm.Lock()
	m.peak = 0
	m.lastPrune = time.Time{}
	m.lm.Unlock()
	m.bytesSent.Store(0)
	m.cur = nil
	m.curDur = 0
	m.curPTS = ptsBase
	m.curStart = time.Time{}
	m.pendingDisc = m.nextSeq > 0
	m.mux = nil
	m.broadcastLocked()
	return nil
}

func (m *Mount) isActive() bool {
	m.mu.Lock()
	active := m.active
	m.mu.Unlock()
	return active
}

// currentTitle returns the current song title without taking m.mu.
func (m *Mount) currentTitle() string {
	if v, ok := m.title.Load().(string); ok {
		return v
	}
	return ""
}

var emptyIcyMetaBlock = []byte{0}

// currentMetaBlock returns the cached ICY metadata block without taking m.mu.
func (m *Mount) currentMetaBlock() []byte {
	if v, ok := m.metaBlock.Load().([]byte); ok && len(v) > 0 {
		return v
	}
	return emptyIcyMetaBlock
}

// SetTitle sets the current song title (icy-title). An empty title clears it.
func (m *Mount) SetTitle(title string) {
	m.mu.Lock()
	title = truncateText(title, 500)
	m.title.Store(title)
	m.metaBlock.Store(icyMetaBlock(title))
	m.mu.Unlock()
}

// truncateText removes control characters, collapses spaces and limits length.
func truncateText(s string, max int) string {
	// Most user agents and titles are plain ASCII with single spaces. Return
	// them unchanged without allocating a cleaned copy.
	if len(s) <= max {
		plain := true
		prevSpace := true
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c < 0x20 || c > 0x7e {
				plain = false
				break
			}
			if c == ' ' {
				if prevSpace {
					plain = false
					break
				}
				prevSpace = true
			} else {
				prevSpace = false
			}
		}
		if plain && !prevSpace {
			return s
		}
	}
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > max {
		s = string(r[:max])
	}
	return s
}

// StopSource marks the mount offline and flushes the partial segment.
func (m *Mount) StopSource() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.active {
		return
	}
	m.flushLocked()
	m.active = false
	m.cur = nil
	m.curDur = 0
	m.curStart = time.Time{}
	m.closeRawSubsLocked()
	m.broadcastLocked()
}

// Feed adds one audio frame to the current segment.
func (m *Mount) Feed(f AudioFrame) error {
	if f.Samples <= 0 || f.SampleRate <= 0 || len(f.Data) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.removed {
		return errors.New("mount point was removed")
	}
	if !m.active {
		return errors.New("source is not active")
	}
	if m.mux == nil {
		st := byte(streamTypeMP3)
		if f.Codec == "aac" {
			st = streamTypeAAC
		}
		m.mux = NewTSMuxer(st)
		m.codec = f.Codec
		m.broadcastLocked()
	}
	m.sampleRate = f.SampleRate
	m.channels = f.Channels
	m.profile = ""
	if f.Codec == "aac" {
		m.profile = f.Profile
	}
	// Average the bitrate over a short window. A single VBR frame can be
	// far above or below the true stream rate, and that makes players and
	// status readers see a changing stream rate.
	m.bitBytes += int64(len(f.Data))
	m.bitDur += float64(f.Samples) / float64(f.SampleRate)
	if m.bitDur >= bitrateWindow {
		if br := int(float64(m.bitBytes) * 8 / m.bitDur); br > 0 {
			m.bitrate = br
		}
		m.bitBytes, m.bitDur = 0, 0
	} else if m.bitrate == 0 {
		m.bitrate = f.Bitrate
	}

	if len(m.cur) == 0 {
		m.curDisc = m.pendingDisc
		m.pendingDisc = false
		if m.curDisc || len(m.segments) == 0 || m.segments[len(m.segments)-1].StartTime.IsZero() {
			m.curStart = time.Now()
		} else {
			// Keep program date times in step with the media duration. This
			// avoids drift when frames arrive in a small burst.
			last := m.segments[len(m.segments)-1]
			m.curStart = last.StartTime.Add(time.Duration(last.Duration * float64(time.Second)))
		}
		m.cur = m.mux.AppendTables(m.cur[:0])
	}
	durTicks := int64(f.Samples) * 90000 / int64(f.SampleRate)
	if durTicks <= 0 {
		durTicks = 1
	}
	m.cur = m.mux.Frame(m.cur, m.curPTS, f.Data)
	m.curPTS += durTicks
	m.curDur += float64(f.Samples) / float64(f.SampleRate)

	// Keep a copy of the frame for the start burst, and share that same
	// immutable copy with all live raw listeners.
	dur := time.Duration(float64(f.Samples) * float64(time.Second) / float64(f.SampleRate))
	if dur <= 0 {
		dur = time.Millisecond
	}
	frame := rawFrame{data: append([]byte(nil), f.Data...), dur: dur}
	m.rawRing.add(frame)
	if len(m.rawSubs) > 0 {
		for sub := range m.rawSubs {
			sub.push(frame)
		}
	}

	if m.curDur >= m.segDuration {
		m.flushLocked()
	}
	return nil
}

func (m *Mount) flushLocked() {
	if len(m.cur) == 0 || m.curDur <= 0 {
		return
	}
	seg := Segment{
		Seq:           m.nextSeq,
		Name:          fmt.Sprintf("seg_%d.ts", m.nextSeq),
		Duration:      m.curDur,
		StartTime:     m.curStart,
		Discontinuity: m.curDisc,
		Data:          m.cur,
	}
	m.nextSeq++
	m.cur = nil
	m.curDur = 0
	m.curStart = time.Time{}
	m.curDisc = false
	m.plCache = nil
	m.segments = append(m.segments, seg)
	m.trimLocked()
	m.broadcastLocked()
}

type trimmedSegment struct {
	seg       Segment
	expiresAt time.Time
}

func (m *Mount) pruneTrimmedLocked(now time.Time) {
	for len(m.trimmed) > 0 && !now.Before(m.trimmed[0].expiresAt) {
		m.trimmed[0] = trimmedSegment{}
		m.trimmed = m.trimmed[1:]
	}
}

func (m *Mount) trimLocked() {
	changed := false
	now := time.Now()
	m.pruneTrimmedLocked(now)
	for len(m.segments) > m.playlistSize {
		old := m.segments[0]
		m.trimmed = append(m.trimmed, trimmedSegment{seg: old, expiresAt: now.Add(segmentGracePeriod)})
		copy(m.segments, m.segments[1:])
		m.segments = m.segments[:len(m.segments)-1]
		changed = true
	}
	// A discontinuity segment at the front no longer needs a tag before it.
	// Move its discontinuity into the sequence number so clients see a
	// stable discontinuity sequence for that segment and the next timeline.
	if len(m.segments) > 0 && m.segments[0].Discontinuity {
		m.segments[0].Discontinuity = false
		m.discSeq++
		changed = true
	}
	if changed {
		m.plCache = nil
	}
}

// playlistLocked renders the HLS media playlist from the segment window.
// The result is cached until the window changes, so serving many listeners
// costs no formatting work per request.
func (m *Mount) playlistLocked() []byte {
	if m.plCache != nil {
		return m.plCache
	}
	if len(m.segments) == 0 {
		return nil
	}
	// TARGETDURATION must stay the same across playlist reloads. A segment
	// can run one audio frame past the configured duration (up to 0.144 s
	// for MP3), so include that headroom even when the window only holds a
	// short partial segment after a source stop.
	maxDur := m.segDuration + 0.15
	for _, s := range m.segments {
		if s.Duration > maxDur {
			maxDur = s.Duration
		}
	}
	target := int(math.Ceil(maxDur - 1e-9))
	if target < 1 {
		target = 1
	}
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:6\n#EXT-X-INDEPENDENT-SEGMENTS\n")
	fmt.Fprintf(&b, "#EXT-X-TARGETDURATION:%d\n", target)
	fmt.Fprintf(&b, "#EXT-X-MEDIA-SEQUENCE:%d\n", m.segments[0].Seq)
	if m.discSeq > 0 {
		fmt.Fprintf(&b, "#EXT-X-DISCONTINUITY-SEQUENCE:%d\n", m.discSeq)
	}
	for i, s := range m.segments {
		if s.Discontinuity && i > 0 {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		if !s.StartTime.IsZero() {
			fmt.Fprintf(&b, "#EXT-X-PROGRAM-DATE-TIME:%s\n", s.StartTime.UTC().Format("2006-01-02T15:04:05.000Z"))
		}
		fmt.Fprintf(&b, "#EXTINF:%.3f,\n%s\n", s.Duration, s.Name)
	}
	m.plCache = []byte(b.String())
	return m.plCache
}

// masterPlaylist renders a single-variant HLS master playlist. Clients can
// read the codec and bandwidth from it before they load the media playlist.
// It returns ok=false until the stream has a segment.
func (m *Mount) masterPlaylist() ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.active || m.codec == "" || len(m.segments) == 0 {
		return nil, false
	}
	var totalBytes int64
	var totalDur float64
	peak := 0
	for _, s := range m.segments {
		if s.Duration <= 0 {
			continue
		}
		br := int(float64(len(s.Data)) * 8 / s.Duration)
		if br > peak {
			peak = br
		}
		totalBytes += int64(len(s.Data))
		totalDur += s.Duration
	}
	if peak <= 0 || totalDur <= 0 {
		return nil, false
	}
	avg := int(float64(totalBytes) * 8 / totalDur)
	peak = (peak + 999) / 1000 * 1000
	avg = (avg + 999) / 1000 * 1000
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:6\n#EXT-X-INDEPENDENT-SEGMENTS\n")
	fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d,CODECS=\"%s\"\nindex.m3u8\n", peak, avg, hlsCodecString(m.codec, m.profile))
	return []byte(b.String()), true
}

func hlsCodecString(codec, profile string) string {
	if codec == "mp3" {
		return "mp4a.40.34"
	}
	switch profile {
	case "Main":
		return "mp4a.40.1"
	case "SSR":
		return "mp4a.40.3"
	case "LTP":
		return "mp4a.40.4"
	case "HE-AAC":
		return "mp4a.40.5"
	default:
		return "mp4a.40.2"
	}
}

// playlist returns the current playlist. When the source is live but no
// segment is ready yet, it waits up to wait for the first segment. The
// returned bytes are shared and must not be modified.
func (m *Mount) playlist(ctx context.Context, wait time.Duration) ([]byte, bool) {
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		m.mu.Lock()
		pl := m.playlistLocked()
		active := m.active
		removed := m.removed
		ch := m.notify
		m.mu.Unlock()

		if len(pl) > 0 {
			return pl, true
		}
		if !active || removed {
			return nil, false
		}
		if timer == nil {
			timer = time.NewTimer(wait)
		}
		select {
		case <-ch:
		case <-timer.C:
			return nil, false
		case <-ctx.Done():
			return nil, false
		}
	}
}

func (m *Mount) segment(name string) (*Segment, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneTrimmedLocked(time.Now())
	for i := range m.segments {
		if m.segments[i].Name == name {
			s := m.segments[i]
			return &s, true
		}
	}
	for i := range m.trimmed {
		if m.trimmed[i].seg.Name == name {
			s := m.trimmed[i].seg
			return &s, true
		}
	}
	return nil, false
}

// noteSent adds delivered listener bytes (HLS or raw) to the mount counter.
func (m *Mount) noteSent(n int64) {
	if n > 0 {
		m.bytesSent.Add(n)
	}
}

// MountSnapshot is a copy of the mount state for the admin API.
type MountSnapshot struct {
	Path            string
	Name            string
	Description     string
	Active          bool
	Codec           string
	Profile         string
	Bitrate         int
	SampleRate      int
	Channels        int
	Source          string
	StartedAt       time.Time
	StationName     string
	StationDesc     string
	StationGenre    string
	StationURL      string
	Title           string
	Listeners       int
	ListenerPeak    int
	ListenerDetails []ListenerSnapshot
	BytesSent       int64
	Segments        int
}

func (m *Mount) snapshot(now time.Time) MountSnapshot {
	return m.snapshotMode(now, false)
}

// snapshotWithListeners also builds and sorts the listener list. Use it only
// for the admin API and the status page, not for frequent status requests.
func (m *Mount) snapshotWithListeners(now time.Time) MountSnapshot {
	return m.snapshotMode(now, true)
}

func (m *Mount) snapshotMode(now time.Time, withListeners bool) MountSnapshot {
	m.lm.Lock()
	if now.Sub(m.lastPrune) >= listenerPruneEvery {
		m.pruneListenersLocked(now)
	}
	listeners := len(m.listeners)
	peak := m.peak
	var details []ListenerSnapshot
	if withListeners {
		details = m.listenerDetailsLocked(now)
	}
	m.lm.Unlock()

	m.mu.Lock()
	defer m.mu.Unlock()
	return MountSnapshot{
		Path:            m.cfg.Path,
		Name:            m.cfg.Name,
		Description:     m.cfg.Description,
		Active:          m.active,
		Codec:           strings.ToUpper(m.codec),
		Profile:         m.profile,
		Bitrate:         m.bitrate,
		SampleRate:      m.sampleRate,
		Channels:        m.channels,
		Source:          m.source,
		StartedAt:       m.startedAt,
		StationName:     m.stationName,
		StationDesc:     m.stationDesc,
		StationGenre:    m.stationGenre,
		StationURL:      m.stationURL,
		Title:           m.currentTitle(),
		Listeners:       listeners,
		ListenerPeak:    peak,
		ListenerDetails: details,
		BytesSent:       m.bytesSent.Load(),
		Segments:        len(m.segments),
	}
}
