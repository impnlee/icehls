package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// tuneInEndpoint is the TuneIn AIR API for now playing updates.
	tuneInEndpoint = "http://air.radiotime.com/Playing.ashx"
	// tuneInMaxRetries is the number of extra attempts after a failed send.
	tuneInMaxRetries = 1
	// tuneInFailedCooldown stops repeated metadata updates from sending the
	// same failed title again for a short time.
	tuneInFailedCooldown = time.Minute
)

// TuneInConfig holds the optional TuneIn now playing settings.
type TuneInConfig struct {
	Enabled    bool   `json:"enabled"`
	StationID  string `json:"station_id"`
	PartnerID  string `json:"partner_id"`
	PartnerKey string `json:"partner_key"`
	Mount      string `json:"mount"` // empty means the only live mount
}

func (t *TuneInConfig) Normalize() {
	t.StationID = strings.TrimSpace(t.StationID)
	t.PartnerID = strings.TrimSpace(t.PartnerID)
	t.PartnerKey = strings.TrimSpace(t.PartnerKey)
	m := strings.TrimSpace(t.Mount)
	if m != "" && !strings.HasPrefix(m, "/") {
		m = "/" + m
	}
	t.Mount = strings.TrimRight(m, "/")
}

func (t TuneInConfig) validate() error {
	if t.Mount != "" && !mountPathRe.MatchString(t.Mount) {
		return fmt.Errorf("tunein.mount %q is invalid: use one segment like /stream", t.Mount)
	}
	if !t.Enabled {
		return nil
	}
	if t.StationID == "" {
		return errors.New("tunein.station_id must not be empty")
	}
	if !strings.HasPrefix(t.StationID, "s") || len(t.StationID) < 2 {
		return errors.New("tunein.station_id must start with s, for example s123456")
	}
	if t.PartnerID == "" {
		return errors.New("tunein.partner_id must not be empty")
	}
	if t.PartnerKey == "" {
		return errors.New("tunein.partner_key must not be empty")
	}
	return nil
}

// splitTuneInTitle splits "Artist - Title" at the first " - ". If there is no
// separator, the whole song is sent as the title with an empty artist.
func splitTuneInTitle(song string) (artist, title string) {
	song = strings.TrimSpace(song)
	if a, t, ok := strings.Cut(song, " - "); ok {
		a, t = strings.TrimSpace(a), strings.TrimSpace(t)
		if a != "" && t != "" {
			return a, t
		}
	}
	return "", song
}

type tuneInUpdate struct {
	cfg      TuneInConfig
	mount    string
	song     string
	artist   string
	title    string
	attempts int
}

// tuneInLast records the last title the notifier tried to send for a station.
// failedAt is zero after a successful send.
type tuneInLast struct {
	song     string
	failedAt time.Time
}

// tuneInNotifier sends now playing updates in the background. It sends each
// song once and keeps a small gap between requests, as TuneIn asks.
type tuneInNotifier struct {
	log            *log.Logger
	client         *http.Client
	endpoint       string
	minGap         time.Duration
	failedCooldown time.Duration

	mu      sync.Mutex
	last    map[string]tuneInLast
	pending map[string]tuneInUpdate
	busy    bool
	next    time.Time
}

func newTuneInNotifier(l *log.Logger) *tuneInNotifier {
	return &tuneInNotifier{
		log:            l,
		client:         &http.Client{Timeout: 8 * time.Second},
		endpoint:       tuneInEndpoint,
		minGap:         5 * time.Second,
		failedCooldown: tuneInFailedCooldown,
		last:           map[string]tuneInLast{},
		pending:        map[string]tuneInUpdate{},
	}
}

// Notify queues a title update. A newer title for the same station and mount
// replaces an older pending one.
func (n *tuneInNotifier) Notify(cfg TuneInConfig, mount, song string) {
	song = strings.TrimSpace(song)
	artist, title := splitTuneInTitle(song)
	if title == "" {
		return
	}
	key := cfg.StationID + "\x00" + mount
	upd := tuneInUpdate{
		cfg:    cfg,
		mount:  mount,
		song:   song,
		artist: artist,
		title:  title,
	}
	n.mu.Lock()
	if l, ok := n.last[key]; ok && l.song == song && (l.failedAt.IsZero() || time.Since(l.failedAt) < n.failedCooldown) {
		n.mu.Unlock()
		return
	}
	if p, ok := n.pending[key]; ok && p.song == song {
		n.mu.Unlock()
		return
	}
	n.pending[key] = upd
	if n.busy {
		n.mu.Unlock()
		return
	}
	n.busy = true
	n.mu.Unlock()
	go n.run()
}

func (n *tuneInNotifier) run() {
	for {
		n.mu.Lock()
		var key string
		var upd tuneInUpdate
		found := false
		for k, v := range n.pending {
			key, upd, found = k, v, true
			break
		}
		if !found {
			n.busy = false
			n.mu.Unlock()
			return
		}
		delete(n.pending, key)
		wait := time.Until(n.next)
		n.mu.Unlock()

		if wait > 0 {
			time.Sleep(wait)
		}

		// A newer title may have arrived during the wait. Send the newest one.
		n.mu.Lock()
		if p, ok := n.pending[key]; ok {
			upd = p
			delete(n.pending, key)
		}
		l, ok := n.last[key]
		alreadySent := ok && l.song == upd.song && l.failedAt.IsZero()
		n.mu.Unlock()
		if alreadySent {
			continue
		}

		err := n.send(upd)
		if err != nil {
			n.log.Printf("tunein update failed mount=%s: %v", upd.mount, err)
		} else {
			n.log.Printf("tunein updated mount=%s artist=%q title=%q", upd.mount, upd.artist, upd.title)
		}

		n.mu.Lock()
		if err == nil {
			n.last[key] = tuneInLast{song: upd.song}
		} else if upd.attempts < tuneInMaxRetries {
			upd.attempts++
			if _, newer := n.pending[key]; !newer {
				n.pending[key] = upd
			}
		} else {
			n.last[key] = tuneInLast{song: upd.song, failedAt: time.Now()}
		}
		n.next = time.Now().Add(n.minGap)
		n.mu.Unlock()
	}
}

func (n *tuneInNotifier) send(upd tuneInUpdate) error {
	q := url.Values{}
	q.Set("partnerId", upd.cfg.PartnerID)
	q.Set("partnerKey", upd.cfg.PartnerKey)
	q.Set("id", upd.cfg.StationID)
	q.Set("title", upd.title)
	q.Set("artist", upd.artist)

	req, err := http.NewRequest(http.MethodGet, n.endpoint+"?"+q.Encode(), nil)
	if err != nil {
		return errors.New("could not build request")
	}
	req.Header.Set("User-Agent", "impnlee Streaming Server/"+appVersion)
	resp, err := n.client.Do(req)
	if err != nil {
		// Do not log the raw error: it can include the full URL and partner key.
		if ue, ok := err.(*url.Error); ok {
			return fmt.Errorf("%s: %v", ue.Op, ue.Err)
		}
		return errors.New("request failed")
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("TuneIn returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// notifyTuneIn sends a title change to TuneIn when the feature is on and the
// mount matches the configured one.
func (s *Server) notifyTuneIn(mountPath, song string) {
	if strings.TrimSpace(song) == "" {
		return
	}
	s.cfgMu.RLock()
	cfg := s.cfg.TuneIn
	s.cfgMu.RUnlock()
	if !cfg.Enabled {
		return
	}
	target := cfg.Mount
	if target == "" {
		target = s.onlyMountPath()
	}
	if target == "" || target != mountPath {
		return
	}
	s.tunein.Notify(cfg, mountPath, song)
}
