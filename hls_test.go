package main

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHLSDiscontinuitySequenceMovesToFront(t *testing.T) {
	m := newMount(MountConfig{Path: "/stream"}, HLSConfig{SegmentDuration: 2, PlaylistSize: 3})
	m.mu.Lock()
	m.segments = []Segment{
		{Seq: 0, Name: "seg_0.ts", Duration: 2},
		{Seq: 1, Name: "seg_1.ts", Duration: 2, Discontinuity: true},
		{Seq: 2, Name: "seg_2.ts", Duration: 2},
		{Seq: 3, Name: "seg_3.ts", Duration: 2},
	}
	m.trimLocked()
	pl := string(m.playlistLocked())
	m.mu.Unlock()

	if !strings.Contains(pl, "#EXT-X-MEDIA-SEQUENCE:1\n") {
		t.Fatalf("media sequence did not move to 1:\n%s", pl)
	}
	if !strings.Contains(pl, "#EXT-X-DISCONTINUITY-SEQUENCE:1\n") {
		t.Fatalf("discontinuity sequence did not move to 1:\n%s", pl)
	}
	if strings.Contains(pl, "\n#EXT-X-DISCONTINUITY\n") {
		t.Fatalf("front discontinuity still has a tag:\n%s", pl)
	}

	m.mu.Lock()
	m.segments = append(m.segments, Segment{Seq: 4, Name: "seg_4.ts", Duration: 2})
	m.trimLocked()
	pl = string(m.playlistLocked())
	m.mu.Unlock()

	if !strings.Contains(pl, "#EXT-X-MEDIA-SEQUENCE:2\n") {
		t.Fatalf("media sequence did not move to 2:\n%s", pl)
	}
	if !strings.Contains(pl, "#EXT-X-DISCONTINUITY-SEQUENCE:1\n") {
		t.Fatalf("discontinuity sequence changed after the front segment left:\n%s", pl)
	}
}

func TestIsPageRequest(t *testing.T) {
	tests := []struct {
		name   string
		target string
		accept string
		dest   string
		want   bool
	}{
		{"Accept text/html", "/xfmnaga/index.m3u8", "text/html,application/xhtml+xml", "", true},
		{"Accept HLS", "/xfmnaga/index.m3u8", "application/vnd.apple.mpegurl", "", false},
		{"Sec-Fetch-Dest document", "/xfmnaga/index.m3u8", "*/*", "document", true},
		{"Sec-Fetch-Dest audio overrides Accept", "/xfmnaga/index.m3u8", "text/html", "audio", false},
		{"playlist query", "/xfmnaga/index.m3u8?playlist=1", "text/html", "document", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.target, nil)
			req.Header.Set("Accept", tt.accept)
			req.Header.Set("Sec-Fetch-Dest", tt.dest)
			if got := isPageRequest(req); got != tt.want {
				t.Fatalf("isPageRequest() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestHLSBrowserAndPlaylistRoutes(t *testing.T) {
	srv := NewServer(&Config{Mounts: []MountConfig{{Path: "/xfmnaga"}}}, "", log.New(io.Discard, "", 0))
	m := srv.mountByPath("/xfmnaga")
	m.mu.Lock()
	m.segments = []Segment{{Seq: 0, Name: "seg_0.ts", Duration: 2, Data: []byte("audio")}}
	m.mu.Unlock()

	tests := []struct {
		name     string
		target   string
		headers  map[string]string
		wantType string
		wantBody string
	}{
		{"browser navigation by Accept", "/xfmnaga/index.m3u8", map[string]string{"Accept": "text/html,application/xhtml+xml"}, "text/html", "<audio"},
		{"browser navigation by Sec-Fetch-Dest", "/xfmnaga/index.m3u8", map[string]string{"Sec-Fetch-Dest": "document", "Accept": "*/*"}, "text/html", "<audio"},
		{"audio element gets playlist", "/xfmnaga/index.m3u8", map[string]string{"Sec-Fetch-Dest": "audio", "Accept": "text/html"}, "application/vnd.apple.mpegurl", "#EXTM3U"},
		{"playlist query bypasses page", "/xfmnaga/index.m3u8?playlist=1", map[string]string{"Sec-Fetch-Dest": "document", "Accept": "text/html"}, "application/vnd.apple.mpegurl", "#EXTM3U"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.target, nil)
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			srv.mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, tt.wantType) {
				t.Fatalf("Content-Type = %q, want prefix %q", got, tt.wantType)
			}
			if !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Fatalf("body missing %q", tt.wantBody)
			}
			if got := rec.Header().Get("Vary"); got != "Accept" {
				t.Fatalf("Vary = %q, want Accept", got)
			}
		})
	}
}

func TestHLSRecentlyTrimmedSegmentStaysAvailable(t *testing.T) {
	m := newMount(MountConfig{Path: "/stream"}, HLSConfig{SegmentDuration: 2, PlaylistSize: 3})
	m.mu.Lock()
	m.segments = []Segment{
		{Seq: 0, Name: "seg_0.ts", Duration: 2, Data: []byte("old")},
		{Seq: 1, Name: "seg_1.ts", Duration: 2},
		{Seq: 2, Name: "seg_2.ts", Duration: 2},
		{Seq: 3, Name: "seg_3.ts", Duration: 2},
	}
	m.trimLocked()
	m.mu.Unlock()

	seg, ok := m.segment("seg_0.ts")
	if !ok {
		t.Fatal("trimmed first segment was not available during grace period")
	}
	if string(seg.Data) != "old" {
		t.Fatalf("trimmed segment data = %q, want %q", seg.Data, "old")
	}

	m.mu.Lock()
	m.trimmed[0].expiresAt = time.Now().Add(-time.Second)
	m.mu.Unlock()
	if _, ok := m.segment("seg_0.ts"); ok {
		t.Fatal("expired trimmed segment still available")
	}
}

func TestHLSTargetDurationStaysStable(t *testing.T) {
	m := newMount(MountConfig{Path: "/stream"}, HLSConfig{SegmentDuration: 2, PlaylistSize: 3})

	m.segments = []Segment{{Seq: 0, Name: "seg_0.ts", Duration: 2.02}}
	pl := string(m.playlistLocked())
	if !strings.Contains(pl, "#EXT-X-TARGETDURATION:3\n") {
		t.Fatalf("full segment target duration:\n%s", pl)
	}

	m.segments = []Segment{{Seq: 1, Name: "seg_1.ts", Duration: 0.4}}
	m.plCache = nil
	pl = string(m.playlistLocked())
	if !strings.Contains(pl, "#EXT-X-TARGETDURATION:3\n") {
		t.Fatalf("short partial segment changed target duration:\n%s", pl)
	}
}
