package main

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func TestSplitTuneInTitle(t *testing.T) {
	tests := []struct {
		song       string
		wantArtist string
		wantTitle  string
	}{
		{"Lady Gaga - Bad Romance", "Lady Gaga", "Bad Romance"},
		{"Artist - Title - Remix", "Artist", "Title - Remix"},
		{"No Separator", "", "No Separator"},
		{" - Leading", "", "- Leading"},
		{"Artist - ", "", "Artist -"},
	}
	for _, tt := range tests {
		artist, title := splitTuneInTitle(tt.song)
		if artist != tt.wantArtist || title != tt.wantTitle {
			t.Fatalf("splitTuneInTitle(%q) = %q, %q; want %q, %q", tt.song, artist, title, tt.wantArtist, tt.wantTitle)
		}
	}
}

func waitTuneInIdle(t *testing.T, n *tuneInNotifier) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		n.mu.Lock()
		idle := !n.busy && len(n.pending) == 0
		n.mu.Unlock()
		if idle {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("TuneIn notifier did not become idle")
}

func TestTuneInNotifierSendsOncePerTitle(t *testing.T) {
	got := make(chan url.Values, 4)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.URL.Query()
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	n := newTuneInNotifier(log.New(io.Discard, "", 0))
	n.endpoint = ts.URL
	n.minGap = 0
	cfg := TuneInConfig{Enabled: true, StationID: "s123456", PartnerID: "pid", PartnerKey: "pkey", Mount: "/stream"}

	n.Notify(cfg, "/stream", "Lady Gaga - Bad Romance")
	select {
	case q := <-got:
		if q.Get("partnerId") != "pid" || q.Get("partnerKey") != "pkey" || q.Get("id") != "s123456" {
			t.Fatalf("credentials in request = %v", q)
		}
		if q.Get("artist") != "Lady Gaga" || q.Get("title") != "Bad Romance" {
			t.Fatalf("song in request = %v", q)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no TuneIn request")
	}
	waitTuneInIdle(t, n)

	n.Notify(cfg, "/stream", "Lady Gaga - Bad Romance")
	waitTuneInIdle(t, n)
	n.Notify(cfg, "/stream", "  Lady Gaga - Bad Romance  ")
	waitTuneInIdle(t, n)
	select {
	case q := <-got:
		t.Fatalf("duplicate TuneIn request: %v", q)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestTuneInNotifierRetriesFailedSend(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	var attempts atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	n := newTuneInNotifier(log.New(io.Discard, "", 0))
	n.endpoint = ts.URL
	n.minGap = 0
	cfg := TuneInConfig{Enabled: true, StationID: "s123456", PartnerID: "pid", PartnerKey: "pkey", Mount: "/stream"}

	n.Notify(cfg, "/stream", "Artist - Title")
	waitTuneInIdle(t, n)
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts after failed send = %d, want 2", got)
	}

	// The failed title waits for the cooldown before a repeated update sends it.
	n.Notify(cfg, "/stream", "Artist - Title")
	waitTuneInIdle(t, n)
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts during cooldown = %d, want 2", got)
	}

	fail.Store(false)
	n.failedCooldown = 0
	n.Notify(cfg, "/stream", "Artist - Title")
	waitTuneInIdle(t, n)
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts after retry notify = %d, want 3", got)
	}
}

func TestTuneInUpdatesFromMetadataEndpoint(t *testing.T) {
	got := make(chan url.Values, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.URL.Query()
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	cfg := DefaultConfig()
	cfg.AdminPassword = "secret"
	cfg.Mounts = []MountConfig{{Path: "/stream", Name: "Main"}}
	cfg.TuneIn = TuneInConfig{Enabled: true, StationID: "s123456", PartnerID: "pid", PartnerKey: "pkey", Mount: "/stream"}
	srv := NewServer(cfg, "", log.New(io.Discard, "", 0))
	srv.tunein.endpoint = ts.URL
	srv.tunein.minGap = 0

	req := httptest.NewRequest(http.MethodGet, "/admin/metadata?mount=/stream&mode=updinfo&song=Artist+-+Title", nil)
	req.SetBasicAuth("admin", "secret")
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("metadata status = %d, want 200", rec.Code)
	}

	select {
	case q := <-got:
		if q.Get("artist") != "Artist" || q.Get("title") != "Title" {
			t.Fatalf("song in request = %v", q)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("metadata update did not reach TuneIn")
	}
}

func TestTuneInConfigValidation(t *testing.T) {
	base := func() *Config {
		c := DefaultConfig()
		c.Mounts = []MountConfig{{Path: "/stream", Name: "Main"}}
		c.TuneIn = TuneInConfig{Enabled: true, StationID: "s123456", PartnerID: "p", PartnerKey: "k"}
		return c
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	c := base()
	c.TuneIn.StationID = "123456"
	if err := c.Validate(); err == nil {
		t.Fatal("station id without s was accepted")
	}
	c = base()
	c.TuneIn.PartnerKey = ""
	if err := c.Validate(); err == nil {
		t.Fatal("empty partner key was accepted")
	}
	c = base()
	c.TuneIn.Mount = "/missing"
	if err := c.Validate(); err == nil {
		t.Fatal("unknown tunein mount was accepted")
	}
}
