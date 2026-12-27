# impnlee IceHLS Streaming Server

IceHLS is a small self-hosted streaming server written in Go. An encoder
pushes MP3 or AAC (ADTS) audio to it with the Icecast source protocol. IceHLS
cuts the audio into MPEG-TS segments and serves them as HLS to many listeners.
It does not transcode, so the CPU load stays low even with many listeners.

## Features

- Icecast source push input: `SOURCE` (HTTP/1.0) and chunked `PUT` (HTTP/1.1)
  on a separate source port. Works with BUTT, ffmpeg, liquidsoap and others.
- HLS output (MPEG-TS, 188-byte packets) per mount point. Segments are shared
  in memory, so each listener costs almost no CPU.
- No transcoding and no ffmpeg. MP3 and ADTS AAC frames are passed through.
- AAC profile detection: Main, LC, SSR and LTP from the ADTS header, and
  HE-AAC (SBR) from the audio frames.
- Icecast-compatible metadata: `icy-name` and other station headers from the
  source, song titles via `/admin/metadata`.
- Icecast-compatible status endpoints: `/status-json.xsl`, `/status.xsl` and
  `/status`, with CORS headers for cross-domain pages.
- Simple JSON API: `/api/streams` (public) and `/api/status`.
- Web admin page with live status and an audio preview player.
- Live configuration: web port and source port change when you save, with no
  restart. A busy port is refused and nothing is saved.
- Runs as a Docker container, a Windows service, a systemd service or a
  plain binary. One static binary, no runtime dependencies.

## Quick start

### Docker

```sh
docker build -t icehls .
docker run -d --name icehls --restart unless-stopped \
  -p 8080:8080 -p 8000:8000 -v ./data:/config icehls
```

Or with Docker Compose:

```sh
docker compose up -d --build
```

The image is based on `scratch` and holds only the static binary. The
container health check calls `icehls healthcheck`, which reads the configured
web port and requests `/healthz`.

### Windows service

Download `icehls-windows-amd64.exe` from the releases or build it:

```powershell
go build -trimpath -ldflags="-s -w" -o icehls.exe .
```

Then, in an Administrator terminal:

```powershell
.\icehls.exe install
.\icehls.exe start
.\icehls.exe status
```

The service starts with the config file next to the exe (`icehls.json`).
Create it once by running `.\icehls.exe` in a console. Use `uninstall` and
`stop` to remove or stop the service. Allow the two ports in Windows Firewall
if other machines must connect.

### Binary (Linux, macOS)

```sh
go build -trimpath -ldflags="-s -w" -o icehls .
./icehls -config ./icehls.json
```

Flags: `-config <path>`, `-listen <host:port>`, `-source-listen <host:port>`,
`-version`. Flags override the config file for that run only.

## Push audio

The default login for encoders is user `source`, password `changeme`. The
default mount is `/stream`. Change the passwords in the admin page (or in
`icehls.json`) before putting the server on the internet.

ffmpeg, MP3:

```sh
ffmpeg -re -i input.mp3 -c:a libmp3lame -b:a 128k -content_type audio/mpeg \
  -f mp3 "icecast://source:changeme@SERVER:8000/stream"
```

ffmpeg, AAC (ADTS):

```sh
ffmpeg -re -i input.mp3 -c:a aac -b:a 96k -content_type audio/aac \
  -f adts "icecast://source:changeme@SERVER:8000/stream"
```

Station name and description come from the source headers `icy-name`,
`icy-description`, `icy-genre` and `icy-url` (names with `ice-` also work).

## Listen

- HLS playlist: `http://SERVER:8080/hls/stream/index.m3u8`
- Public stream API: `http://SERVER:8080/api/streams`
- Icecast status JSON: `http://SERVER:8080/status-json.xsl`
- Icecast-style status page: `http://SERVER:8080/status.xsl`
- Admin page: `http://SERVER:8080/admin/` (user `admin`, password `changeme`)
- Health check: `http://SERVER:8080/healthz`

HLS listeners can use any player that supports HLS (Safari, hls.js, VLC, TiviMate,
...). The server sends `Access-Control-Allow-Origin: *` for HLS and status
endpoints.

## Song titles (metadata)

Read the title in any Icecast client:

```sh
curl -s http://SERVER:8080/status-json.xsl
```

The format matches Icecast 2: `icestats.source.title` holds the current song
title. With one live stream, `source` is an object; with two or more, it is an
array. Add `?mount=/stream` to select one mount. `/status.xsl` shows the same
data and short code examples.

Set the title from an encoder or script:

```sh
curl -u source:PASSWORD \
  "http://SERVER:8080/admin/metadata?mount=/stream&mode=updinfo&song=Artist+-+Title"
```

`admin` and the mount's source password are both accepted. `artist` and
`title` can be sent as separate fields, or `icy-title` instead of `song`. An
empty `song=` clears the title. The title resets when a new source connects.

## Configuration

`icehls.json` is created on first start:

```json
{
  "listen": ":8080",
  "source_listen": ":8000",
  "source_password": "changeme",
  "admin_password": "changeme",
  "mounts": [
    {
      "path": "/stream",
      "name": "Main stream",
      "description": ""
    }
  ],
  "hls": {
    "segment_duration": 4,
    "playlist_size": 6
  }
}
```

- `listen`: web admin, HLS and status port. Applies live on save.
- `source_listen`: Icecast source push port. Applies live on save.
- `mounts[].password`: optional per-mount source password.
- `hls.segment_duration`: 2 to 15 seconds. Shorter means lower delay.
- `hls.playlist_size`: 3 to 30 segments in the playlist.

The admin page can change all of these. The file is written with mode 0600 and
replaced atomically.

## Notes

- Codecs: MP3 (MPEG 1/2/2.5 Layer III) and ADTS AAC. The ADTS header gives
  the AAC profile (Main, LC, SSR, LTP). HE-AAC (SBR) has no ADTS flag, so
  IceHLS checks the first frames for SBR data and then reports the profile as
  `HE-AAC`. This works for mono and stereo streams. Sample rate and channel
  count stay the core values from the ADTS header. Ogg, Opus and Vorbis sources
  are refused.
- CPU and memory: frames are parsed and muxed once per source, not per
  listener. The muxer reuses its buffers, so steady-state muxing allocates no
  memory per packet. Segment data is shared between listeners.
- The admin preview player uses [hls.js](https://github.com/video-dev/hls.js)
  1.5.20 (Apache-2.0). If `web/hls.min.js` is not present at build time, the
  page loads it from jsDelivr.
- The container runs as root because it writes `/config`. Mount `/config` to a
  host directory you control.
- Change the default passwords before opening the ports to the internet. It is
  best to put a TLS proxy (Caddy, nginx, Traefik) in front for HTTPS.
