# impnlee Streaming Server benchmark

Two small tools measure CPU, memory and bandwidth of the impnlee Streaming
Server under many simulated HLS listeners.

- `loadgen.go` is a Go HLS listener simulator. Each listener uses its own
  `127.x.y.z` loopback IP, polls the playlist, and fetches new segments at the
  live edge. It prints a JSON summary (requests, bytes, errors, status codes).
- `bench.py` runs one benchmark. It starts a server with a fresh config, pushes
  a 90 s MP3 test tone from FFmpeg, waits for the first segment, then runs
  `loadgen` for 60 s and samples the server process.

## What it measures

- CPU of the server process, from `/proc/<pid>/stat` (user + system time).
- Memory of the server process, from `/proc/<pid>/status` (`VmRSS` samples and
  peak `VmHWM`).
- Bandwidth, from the bytes the load generator received, and from the
  Icecast-style `total_bytes_sent` counter before and after the window.

The server is pinned to CPU 0. FFmpeg and the load generator share CPU 1. This
keeps the load generator from stealing CPU from the server, but the load
generator still runs on the same machine. Treat the numbers as a relative
comparison, not as absolute capacity.

## Requirements

- Linux (uses `/proc` and `sched_setaffinity`).
- Go 1.23 for `loadgen.go`. `bench.py` expects it at `~/tools/go/bin/go`.
- FFmpeg with `libmp3lame` and the Icecast output muxer. `bench.py` expects it
  at `/opt/freebuff/ffmpeg/bin/ffmpeg`. Edit the `FFMPEG` and `GO` constants
  in `bench.py` if your paths differ.

## Run

Build the binary to test, and optionally a binary from an older commit:

```sh
go build -trimpath -ldflags="-s -w" -o dist/icehls .
mkdir -p .bench/old
git archive <old-commit> | tar -x -C .bench/old
(cd .bench/old && go build -trimpath -ldflags="-s -w" -o ../icehls-old .)
```

Run the two cases on each binary. Arguments are: binary, label, listeners,
optional output JSON, optional poll interval, optional jitter.

```sh
# Normal load: 200 listeners, poll every 1 s with 0-200 ms jitter.
python3 bench/bench.py dist/icehls new 200
python3 bench/bench.py .bench/icehls-old old 200

# Playlist-heavy load: 300 listeners, poll every 100 ms, no jitter.
python3 bench/bench.py dist/icehls new-poll 300 .bench/result-new-poll.json 100ms 0s
python3 bench/bench.py .bench/icehls-old old-poll 300 .bench/result-old-poll.json 100ms 0s
```

`bench.py` writes its config, logs and the load generator output under
`.bench/`. The JSON result contains the rolled-up numbers for both the server
and the client.

## Measured results

Measured on a 2-core VM, 3.9 GB RAM. MP3 128 kbps, 4 s segments, playlist of 6,
60 s window, 0 errors. "Old" is commit `0a46297`. "New" is commit `5b74fdd`
(separate listener lock, pruned stale listeners, cached playlist, atomic byte
counter, one snapshot per status request).

### Normal load: 200 listeners, poll 1 s + 200 ms jitter

| Build | CPU (s) | CPU (% of one core) | RSS avg (MB) | RSS peak (MB) | Bytes delivered (MB) |
| --- | --- | --- | --- | --- | --- |
| old | 4.98 | 8.3 | 18.24 | 18.69 | 264.4 |
| new | 3.90 | 6.5 | 18.44 | 18.85 | 264.4 |

One run each. The saving is about 22% of CPU.

### Playlist-heavy load: 300 listeners, poll 100 ms, no jitter

| Build | Run | CPU (s) | CPU (% of one core) | RSS avg (MB) | RSS peak (MB) | Bytes delivered (MB) |
| --- | --- | --- | --- | --- | --- | --- |
| old | 1 | 15.87 | 26.4 | 22.03 | 22.36 | 429.8 |
| old | 2 | 14.73 | 24.5 | 21.94 | 22.28 | 432.8 |
| new | 1 | 8.31 | 13.8 | 21.77 | 22.36 | 433.2 |
| new | 2 | 9.36 | 15.6 | 21.74 | 21.90 | 431.7 |

Two runs each. Average CPU goes from 15.30 s to 8.84 s, about 42% less.

### Notes

- Memory did not change in a measurable way. Both builds stay around 18 MB at
  normal load and 22 MB in the playlist-heavy case. Most of it is the segment
  buffers, not listener state.
- Bytes delivered are the same for both builds. The change cuts CPU, not
  network use.
- The test audio and the push rate are small. A real stream with many more
  listeners will use more CPU for the same per-listener cost.

## v1.7.0 comparison

Measured on the same 2-core VM, MP3 128 kbps, 4 s segments, playlist of 6,
60 s window, 0 errors. "Before" is the uncommitted v1.6.0 tree just before the
v1.7.0 hot-path changes. Three runs each; the server is pinned to CPU 0.

### Playlist-heavy load: 300 listeners, poll 100 ms, no jitter

| Build | CPU runs (s) | Median CPU (s) | CPU % of one core | RSS avg (MB) | Errors |
| --- | --- | --- | --- | --- | --- |
| before | 5.07, 7.26, 5.51 | 5.51 | 8.4 to 12.1 | 22.1 to 22.3 | 0 |
| v1.7.0 | 4.90, 5.24, 5.92 | 5.24 | 8.2 to 9.9 | 22.1 to 22.2 | 0 |

HLS request counts were the same (about 177,000 playlists and 4,500 segments
per run). Host CPU timing was noisy, so the median is the better comparison.
Median CPU time is about 5% lower; memory is unchanged. The v1.7.0 hot path
removes a lock on mount lookup, checks trusted proxies once per request, uses
IPv4/IPv6 proxy lists, avoids a joined string for the listener key, and skips
text cleanup for plain ASCII user agents.

### Raw relay: 150 listeners, 60 s

| Build | CPU (s) | CPU % of one core | RSS (MB) | Errors | ICY blocks |
| --- | --- | --- | --- | --- | --- |
| before | 1.14 | 1.9 | 20.66 | 0 | 7,777 |
| v1.7.0 | 1.16 | 1.9 | 20.60 | 0 | 8,096 |

Raw relay CPU and memory are unchanged within noise. The VBR AAC raw smoke
check still starts with a 32 KB burst at 0.0 s, reports 102 to 103 kbps, sends
the song title in ICY metadata, and decodes with FFmpeg without errors.
