//go:build ignore

// loadgen simulates many HLS listeners against an impnlee Streaming Server.
// Run: go run bench/loadgen.go -base http://127.0.0.1:18080 -mount stream -listeners 200 -duration 60s
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var segRe = regexp.MustCompile(`(?:^|/)seg_(\d+)\.ts$`)

type listenerResult struct {
	PlaylistBytes int64
	SegmentBytes  int64
	Playlists     int64
	Segments      int64
	Errors        int64
	Statuses      map[int]int64
}

type summary struct {
	Listeners     int              `json:"listeners"`
	DurationSec   float64          `json:"duration_sec"`
	PlaylistReqs  int64            `json:"playlist_requests"`
	SegmentReqs   int64            `json:"segment_requests"`
	PlaylistBytes int64            `json:"playlist_bytes"`
	SegmentBytes  int64            `json:"segment_bytes"`
	TotalBytes    int64            `json:"total_bytes"`
	Errors        int64            `json:"errors"`
	Statuses      map[string]int64 `json:"statuses"`
	ElapsedSec    float64          `json:"elapsed_sec"`
	ThroughputMbs float64          `json:"throughput_mbps"`
}

func loopIP(n int) net.IP {
	return net.IPv4(127, byte(1+(n/65000)%250), byte(1+(n/250)%250), byte(2+n%250))
}

func runListener(idx int, base, mount string, poll, jitter time.Duration, stop <-chan struct{}, res *listenerResult) {
	ip := loopIP(idx)
	tr := &http.Transport{
		MaxIdleConns:        4,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     30 * time.Second,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			LocalAddr: &net.TCPAddr{IP: ip},
		}).DialContext,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Timeout: 10 * time.Second, Transport: tr}
	playlistURL := fmt.Sprintf("%s/hls/%s/index.m3u8", base, mount)
	baseURL := fmt.Sprintf("%s/hls/%s/", base, mount)

	lastSeq := -1
	first := true
	rng := rand.New(rand.NewSource(int64(idx)))
	// Stagger the poll phase so requests spread over the interval.
	startJitter := time.Duration(rng.Int63n(int64(poll)))
	select {
	case <-time.After(startJitter):
	case <-stop:
		return
	}

	for {
		body, status, err := fetch(client, playlistURL)
		res.Statuses[status]++
		if err != nil || status != 200 {
			res.Errors++
		} else {
			res.Playlists++
			res.PlaylistBytes += int64(len(body))
			var segs []int
			for _, line := range strings.Split(string(body), "\n") {
				line = strings.TrimSpace(line)
				if m := segRe.FindStringSubmatch(line); m != nil {
					if n, err := strconv.Atoi(m[1]); err == nil {
						segs = append(segs, n)
					}
				}
			}
			if first {
				// A new live listener starts at the live edge.
				if len(segs) > 0 {
					lastSeq = segs[len(segs)-1] - 1
				}
				first = false
			}
			for _, seq := range segs {
				if seq <= lastSeq {
					continue
				}
				segBody, st, err := fetch(client, fmt.Sprintf("%sseg_%d.ts", baseURL, seq))
				res.Statuses[st]++
				if err != nil || st != 200 || len(segBody) == 0 {
					res.Errors++
					continue
				}
				res.Segments++
				res.SegmentBytes += int64(len(segBody))
				lastSeq = seq
			}
		}
		wait := poll
		if jitter > 0 {
			wait += time.Duration(rng.Int63n(int64(jitter)))
		}
		select {
		case <-time.After(wait):
		case <-stop:
			return
		}
	}
}

func fetch(client *http.Client, url string) (string, int, error) {
	resp, err := client.Get(url)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", resp.StatusCode, err
	}
	return string(b), resp.StatusCode, nil
}

func main() {
	base := flag.String("base", "http://127.0.0.1:8080", "server base URL")
	mount := flag.String("mount", "stream", "mount name")
	listeners := flag.Int("listeners", 200, "number of simulated listeners")
	duration := flag.Duration("duration", 60*time.Second, "test duration")
	poll := flag.Duration("poll", time.Second, "playlist poll interval")
	jitter := flag.Duration("jitter", 200*time.Millisecond, "extra random poll delay")
	out := flag.String("out", "", "write JSON summary to this file")
	flag.Parse()

	// Warm the first request path before the clock starts.
	if _, st, err := fetch(http.DefaultClient, fmt.Sprintf("%s/hls/%s/index.m3u8", *base, *mount)); err != nil || st != 200 {
		fmt.Fprintf(os.Stderr, "stream not ready: status=%d err=%v\n", st, err)
		os.Exit(2)
	}

	results := make([]listenerResult, *listeners)
	for i := range results {
		results[i].Statuses = map[int]int64{}
	}
	stopCh := make(chan struct{})
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < *listeners; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			done := make(chan struct{})
			go func() {
				<-stopCh
				close(done)
			}()
			runListener(i, *base, *mount, *poll, *jitter, done, &results[i])
		}(i)
	}
	time.Sleep(*duration)
	elapsed := time.Since(start)
	close(stopCh)
	wg.Wait()

	sum := summary{
		Listeners:   *listeners,
		DurationSec: duration.Seconds(),
		ElapsedSec:  elapsed.Seconds(),
		Statuses:    map[string]int64{},
	}
	for i := range results {
		r := &results[i]
		sum.PlaylistReqs += r.Playlists
		sum.SegmentReqs += r.Segments
		sum.PlaylistBytes += r.PlaylistBytes
		sum.SegmentBytes += r.SegmentBytes
		sum.Errors += r.Errors
		for st, n := range r.Statuses {
			sum.Statuses[strconv.Itoa(st)] += n
		}
	}
	sum.TotalBytes = sum.PlaylistBytes + sum.SegmentBytes
	sum.ThroughputMbs = float64(sum.TotalBytes*8) / elapsed.Seconds() / 1e6
	data, _ := json.MarshalIndent(sum, "", "  ")
	data = append(data, '\n')
	if *out != "" {
		if err := os.WriteFile(*out, data, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	os.Stdout.Write(data)
}
