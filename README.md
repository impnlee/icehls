# impnlee Streaming Server

impnlee Streaming Server is a small self-hosted streaming server written in Go.
An encoder pushes MP3 or AAC (ADTS) audio to it with the Icecast source
protocol. The server cuts the audio into MPEG-TS segments and serves them as
HLS to many listeners.
It does not transcode, so the CPU load stays low even with many listeners.

## Features

- Icecast source push input: `SOURCE` (HTTP/1.0) and chunked `PUT` (HTTP/1.1)
  on a separate source port. Works with BUTT, ffmpeg, liquidsoap and others.
- HLS output (MPEG-TS, 188-byte packets) per mount point. Segments are shared
  in memory, so each listener costs almost no CPU.
- Browser player page on mount URLs (`/stream`): tries HLS first and falls
  back to raw audio on a fatal HLS error or after 8 seconds without playback.
  Non-browser requests still get the raw audio stream.
- Icecast-style raw audio relay at `/stream`: the original MP3 or ADTS AAC
  frames, for old players and `<audio>` tags. ICY metadata (`Icy-MetaData: 1`)
  carries the song title. Each new listener gets a start burst of up to 6 s
  (max 64 KB) of recent audio, like Icecast burst-on-connect, so mobile
  players start with a buffer. The bitrate is averaged over 3 s, so VBR
  encoders do not make status and headers jump.
- No transcoding and no ffmpeg. MP3 and ADTS AAC frames are passed through.
- AAC profile detection: Main, LC, SSR and LTP from the ADTS header, and
  HE-AAC (SBR) from the audio frames.
- Icecast-compatible metadata: `icy-name` and other station headers from the
  source, song titles via `/admin/metadata` or `/admin.cgi`, on the web port or
  the source port.
- Icecast-compatible status endpoints: `/status-json.xsl`, `/status.xsl` and
  `/status`, with CORS headers for cross-domain pages.
- Current listener details on the admin page and status page: IP address,
  country, user agent, listening time, and HLS or raw source. The admin page
  also shows region, city and ISP from a free IP lookup service (ipwho.is).
  On the admin page, click the Listeners number on a live mount card to open
  the listener overlay. The public status page masks the last part of each IP
  address and does not show region, city or ISP. If a proxy does not send a
  country header, the server fills the country from the IP lookup.
- Trusted proxy headers: client IP and country come from Cloudflare (its ranges
  are built in), loopback (for a local tunnel), or configured
  `trusted_proxies`. Remote clients cannot fake them with headers.
- Simple JSON API: `/api/streams` (public) and `/api/status`.
- Web admin page with Streams, Configuration and Trusted proxies tabs, live
  status, an audio preview player, and a listener details overlay.
- Live configuration: web port and source port change when you save, with no
  restart. A busy port is refused and nothing is saved.
- Automatic version check against GitHub releases, with one-click self-update
  in the admin page and an optional fully automatic update mode.
- Release workflow: a `v*` tag builds Windows, Linux and macOS zips and
  attaches them to the GitHub release.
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

To update a binary from the command line:

```sh
./icehls update
```

It checks GitHub for a newer release, downloads the zip for your OS and CPU,
checks the checksum, and replaces the running program file. Start the server
again to use the new version.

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

Behind a reverse proxy, connect the encoder to the source port directly (for
example `127.0.0.1:8000` on the server PC). The proxy forwards the web port,
not the source port. See **Local reverse proxy** below.

## Listen

- Raw Icecast audio stream: `http://SERVER:8080/stream`. It sends the MP3 or
  ADTS AAC frames directly, like Icecast. Use it in `<audio>` tags and old
  Icecast players. Send `Icy-MetaData: 1` to get ICY metadata blocks with
  `StreamTitle` every 16000 audio bytes (`icy-metaint: 16000`).
- A new raw listener first gets up to 6 s (max 64 KB) of recent audio in one
  burst, then live audio. This adds start delay to the raw stream, but gives
  mobile devices a buffer against network jitter. A slow raw listener can
  queue up to 384 frames (about 9 to 12 s). If it falls further behind, the
  oldest queued frames are dropped, so it stays connected and catches up
  with live audio. Writing to a listener that stops reading fails after
  about 30 s, so it never blocks the source or other listeners.
- The source port (`source_listen`, `8000` by default) also serves the public
  status, API, HLS and raw stream paths, like an Icecast server. Encoders can
  send metadata updates there.
- Browser player page: when a browser opens `http://SERVER:8080/stream` (a
  page request with `Accept: text/html`), the server serves a small player page
  instead of raw audio. `/stream/` works the same way. The page tries HLS
  first and switches to the raw audio stream on a fatal HLS error or after
  8 seconds without playback. `<audio>` elements, Icecast players and scripts
  do not ask for `text/html`, so they still get the raw stream. Add `?raw=1`
  to force the raw stream, even in a browser. Opening `/stream/index.m3u8`
  or `/stream/master.m3u8` in a browser also shows the player page; add
  `?playlist=1` to show the playlist text.
- HLS playlist: `http://SERVER:8080/stream/index.m3u8` and
  `http://SERVER:8080/hls/stream/index.m3u8`. Use the web port (`listen`)
  for listeners; the source port serves the same paths too.
- HLS master playlist: `http://SERVER:8080/stream/master.m3u8`. It has one
  variant and lists the codec and bandwidth for players that expect a
  master playlist, such as TuneIn. `index.m3u8` remains the media playlist.
- Stream URLs in JSON: `/status-json.xsl` sources have `listenurl` and
  `raw_url` (raw audio) and `hls_url` (HLS playlist). `/api/streams` entries
  and `/api/status` mounts have `stream_url` and `raw_url` (raw audio) and
  `hls_url` (HLS playlist). The admin page uses `raw_url` and `hls_url` for
  its stream URL rows.
- Public stream API: `http://SERVER:8080/api/streams`
- Icecast status JSON: `http://SERVER:8080/status-json.xsl`
- Icecast-style status page: `http://SERVER:8080/status.xsl`
- Admin page: `http://SERVER:8080/admin/` (user `admin`, password `changeme`)
- Update status (admin login): `http://SERVER:8080/api/update`
- Restart the server (admin login): `http://SERVER:8080/api/restart`
- Health check: `http://SERVER:8080/healthz`

HLS listeners can use any player that supports HLS (Safari, hls.js, VLC, TiviMate,
...). The server sends `Access-Control-Allow-Origin: *` for HLS and status
endpoints. The player page and playlists send `Vary: Accept`, so caches keep
the HTML page and the playlist apart. The browser player page loads the
bundled hls.js from `/admin/hls.min.js`.

Latency: the server publishes a segment as soon as it is full, so the delay
comes from the segment length and the player buffer. Most players start two
to three segments behind the live edge. With the default 2 s segments that is
about 4 to 6 s, plus network and decode time. Set `hls.segment_duration` to 1
for lower latency, or keep 2 to 4 for fewer requests and smoother playback on
slow links. The admin preview player starts two segments behind the edge.

The status page starts with Icecast-style server statistics: server ID and
name, start time, uptime, host, admin, live/total streams, listeners now,
listener peak, average bandwidth, data sent to listeners, and HLS request
counts. Each live mount shows listeners, listener peak, now playing, bitrate,
format and uptime.

The admin page and the public status page also show current listeners: IP
address, country, user agent, listening time, and whether they use HLS or the
raw stream. The admin page also shows region, city and ISP. The server looks up
each new public IP address with ipwho.is (HTTPS, no API key) in the
background and keeps the result for 24 hours. Private and loopback addresses
are not looked up. Set `listener_lookup` to `false` (or clear **Look up
listener IP location and ISP** in the Configuration tab) to turn the lookup
off. The public status page masks the last part of each IP address and does
not show region, city or ISP; the admin page shows the full address. The
client IP comes from `CF-Connecting-IP`, `X-Real-IP`, or the first untrusted
`X-Forwarded-For` address. Country comes from `CF-IPCountry` when a trusted
proxy sends it. When that header is missing, the server fills the country from
the IP lookup (if `listener_lookup` is on) on the admin page and on the
public status page.

These headers are trusted only when the request comes directly from Cloudflare,
loopback, or an address or CIDR range in `trusted_proxies`. Cloudflare's
ranges and loopback (`127.0.0.0/8` and `::1`) are built in. A Cloudflare Tunnel
(`cloudflared`) on the same PC uses loopback, so it needs no extra setting. If
`cloudflared` runs on another PC or in a Docker container, add the address it
connects from in the admin page's **Trusted proxies** tab (or `trusted_proxies`
in `icehls.json`). Add another TLS proxy's address in the same way. Requests
from other addresses use the direct connection IP and have no country, so
remote clients cannot fake their IP or country with headers. Programs on the
server PC can set these headers, because loopback is trusted.

Bitrate: status JSON, the raw stream `icy-br` and `ice-audio-info` headers,
the status page and the admin page show a 3-second average. Encoder VBR
frames often change size from frame to frame; the audio frames are still
passed through unchanged, with no transcoding or pitch change.

HLS buffering: the playlist window is `hls.playlist_size` ×
`hls.segment_duration`. The default is 10 × 2 s, about 20 s. This gives
mobile HLS players more history to buffer and recover from a short network
stall. Standard players still start near the live edge, so the larger window
adds no startup delay. Each extra segment stays in memory on the server; at a
96 to 130 kbps audio stream, one 2 s segment is about 25 to 34 KB. Existing
config files keep their saved `playlist_size`; set it to 10 in the admin page
or in `icehls.json` to use the new default.

## Local reverse proxy

You can put a reverse proxy on the same PC in front of impnlee Streaming
Server. The proxy takes the public connection and passes it to the server on
`127.0.0.1:8080`. The server trusts loopback by default, so it reads the real
listener IP from the proxy headers with no extra setting.

The proxy must set these headers on every request:

- `X-Forwarded-For`: the real client IP. The proxy adds it at the end, for
  example `X-Forwarded-For: $proxy_add_x_forwarded_for` (nginx) or
  `X-Forwarded-For: {client_ip}` (Caddy). The server reads from the right and
  skips trusted addresses, so a client cannot fake its IP.
- `X-Forwarded-Proto`: the original scheme, `http` or `https`. The server uses it
  to build the correct links in the status page.

Optional: set `X-Real-IP` to the same client IP, or `CF-IPCountry` to a
2-letter country code.

Example for nginx:

```nginx
server {
    listen 80;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

If the proxy runs on another PC or in a Docker container, it does not connect
from loopback. Add its address or CIDR range in the admin page's **Trusted
proxies** tab, or in `trusted_proxies` in `icehls.json`. Without that, the server
ignores the headers and shows the proxy's connection IP.

### Encoder and title updates through a proxy

The proxy accepts HTTPS on port 443 and forwards it to the server web port.
It does not forward the source port (`source_listen`, `8000` by default).
Use these paths behind the proxy:

- **Encoder (audio push):** connect to the server source port directly, for
  example `icecast://source:PASSWORD@127.0.0.1:8000/stream` when the encoder
  runs on the server PC, or the server's LAN address with port `8000`
  when the encoder runs on the same local network. Do not use the proxy
  address with port `8000`; that port is closed on the proxy.
- **Title updates (script or encoder metadata):** use the public HTTPS
  address on port `443`:

  ```sh
  curl -u source:PASSWORD \
    "https://stream.impnlee.com/admin/metadata?mount=/xfmnaga&mode=updinfo&song=Artist+-+Title"
  ```

  `/admin.cgi` works in the same way. A script on the server PC can also use
  `http://127.0.0.1:8080/admin/metadata`.

For the live server, `stream.impnlee.com` is a CNAME to `proxy.impnlee.com`.
Only port `443` is open on the proxy. Listeners, HLS, the raw stream, status,
the API, the admin page, and title updates all use
`https://stream.impnlee.com` on port `443`. When the admin page is opened
through a proxy, its encoder URL uses a direct local address for the source
port instead of the proxy host.

## Song titles (metadata)

Read the title in any Icecast client:

```sh
curl -s http://SERVER:8080/status-json.xsl
```

The format matches Icecast 2: `icestats.source.title` holds the current song
title, and `mount` and `listenurl` identify the mount. With one live stream,
`source` is an object; with two or more, it is an array. Add `?mount=/stream`
to select one mount. `/status.xsl` shows the same
data and short code examples. The JSON also has server totals: `listeners`,
`listener_peak`, `sources`, `streams`, and per-source `listener_peak` and
`total_bytes_sent`.

Set the title from an encoder or script:

```sh
curl -u source:PASSWORD \
  "http://SERVER:8080/admin/metadata?mount=/stream&mode=updinfo&song=Artist+-+Title"
```

Icecast encoders normally send this request to the same port that they push
audio to (`source_listen`, `8000` by default). The server accepts it there too, as
well as on the web port. `/admin/metadata`, `/admin/metadata.xsl`,
`/admin/metadata.json` and the Shoutcast-style `/admin.cgi` path all work.
Behind a TLS proxy, use `https://stream.impnlee.com/admin/metadata` on port
`443` (see **Local reverse proxy**).

`admin` and the mount's source password are both accepted. `artist` and
`title` can be sent as separate fields, or `icy-title` instead of `song`. An
empty `song=` clears the title. `pass=` or `password=` in the URL or form body
is also accepted for Shoutcast-style clients. On `/admin.cgi`, a missing mount
uses the only live mount (or the only configured mount). The title resets when
a new source connects, unless the source sends an `icy-title` or `ice-title`
header. The new title is also sent as ICY `StreamTitle` on the raw audio stream
at the next metadata block, and it shows in `/status-json.xsl` and
`/api/streams`.

A source that stops sending audio for 30 s is disconnected, so a dead encoder
is dropped and does not keep listeners waiting.

### TuneIn now playing

The server can send the current song to TuneIn with the TuneIn AIR API
(`http://air.radiotime.com/Playing.ashx`). TuneIn then shows live song titles
and playlist history.

Enter your TuneIn station ID (with the `s`), partner ID and partner key in
the admin page's **Configuration** tab under **TuneIn now playing**, or in
`icehls.json`:

```json
"tunein": {
  "enabled": true,
  "station_id": "s123456",
  "partner_id": "your-partner-id",
  "partner_key": "your-partner-key",
  "mount": "/xfmnaga"
}
```

The server sends an update when the song title changes, from
`/admin/metadata` or from the `icy-title` header of a new source. It splits
the song at the first ` - ` into artist and title. It marks a title as sent
only after a successful request, tries once more after a failed request, and
keeps a small gap between requests, as TuneIn asks. Leave
`mount` empty to use the only live mount. TuneIn does not update its station
page in real time; changes can take up to a day to appear. Keep the partner
key private: `icehls.json` is written with mode 0600. Do not commit it.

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
    "segment_duration": 2,
    "playlist_size": 10
  },
  "update_check": true,
  "auto_update": false,
  "listener_lookup": true,
  "tunein": {
    "enabled": false,
    "station_id": "",
    "partner_id": "",
    "partner_key": "",
    "mount": ""
  }
}
```

- `listen`: web admin, HLS and status port. Applies live on save.
- `source_listen`: Icecast source push port. Applies live on save.
- `mounts[].password`: optional per-mount source password.
- `hls.segment_duration`: 1 to 15 seconds. Default 2. Shorter means lower
  latency to listeners, and more requests.
- `hls.playlist_size`: 3 to 30 segments in the playlist. Default 10 (about
  20 s with 2 s segments).
- `update_check`: ask GitHub for the latest release when the server starts and
  every 6 hours. Default `true`.
- `trusted_proxies`: optional list of extra proxy IP addresses or CIDR ranges,
  for example `["192.168.1.10"]` for a tunnel or proxy on another PC.
  Cloudflare ranges and loopback are always trusted.
- `auto_update`: install a newer release, replace the program file and
  restart the server without a click. Default `false`.
- `listener_lookup`: look up each new listener IP address to show region,
  city and ISP on the admin page, and to fill the country on the public status
  page when no proxy country header is sent. Default `true`. Set it to `false`
  to turn the lookup off; no listener IP address is then sent to the lookup
  service.
- `tunein`: optional TuneIn now playing settings. `enabled` turns updates on.
  `station_id` starts with `s`. `partner_id` and `partner_key` come from
  TuneIn. `mount` is optional; empty means the only live mount.

The admin page can change all of these. Open its **Configuration** or
**Trusted proxies** tab, or go straight to `/admin/#trusted-proxies`. The file
is written with mode 0600 and replaced atomically.

## Releases

The GitHub Actions workflow in `.github/workflows/release.yml` runs when you
push a version tag:

```sh
git tag v1.14.0
git push origin v1.14.0
```

It builds and attaches one zip per target plus `checksums.txt`:

- `icehls-windows-amd64.zip` (`icehls.exe` and `README.md`)
- `icehls-linux-amd64.zip`, `icehls-linux-arm64.zip`
- `icehls-darwin-amd64.zip`, `icehls-darwin-arm64.zip`

The version tag (without the leading `v`) is written into the binary, so
`icehls -version` prints `impnlee Streaming Server` and the release version.

## Updates

The server compares its own version with the latest GitHub release of
`impnlee/icehls`. The admin page shows the result and has buttons to check
again and to install an update.

- **Check only:** with `update_check: true`, the server checks at start and
  every 6 hours. No file is changed.
- **Automatic update:** with `auto_update: true`, a newer release is installed
  as soon as it is found. The new zip is checked against `checksums.txt`, the
  program file is replaced, and the server restarts.
- **Manual install:** click **Update now** in the admin page, or call:

```sh
curl -u admin:PASSWORD -X POST http://SERVER:8080/api/update \
  -H 'Content-Type: application/json' -d '{"action":"install"}'
```

`GET /api/update` returns the current and latest version, and
`POST /api/update` with `{"action":"check"}` checks GitHub at once. Both need
the admin password.

## Restart

Click **Restart server** on the Streams tab of the admin page, or call:

```sh
curl -u admin:PASSWORD -X POST http://SERVER:8080/api/restart
```

The server stops, then starts again with the same config. Listeners and encoders disconnect for a few seconds and must reconnect. The config file is not changed. If the server runs as a Windows service, it starts a helper (`icehls restart`) that stops and starts the service. In Docker, use `docker restart icehls` instead.

Notes: the config file is not changed by an update. On Linux and macOS the
new binary is swapped in and the process restarts itself. On Windows the old
`icehls.exe` is kept as `icehls.exe.old` and removed at the next start; when
the server runs as a Windows service, it starts a small helper (`icehls restart`)
that stops and starts the service, so the new version loads by itself. If the
helper cannot start, restart the service by hand. In Docker, update the image
instead and keep these options off. If
the server cannot write next to its own program file, the update fails with
a clear error and nothing is changed.

## Notes

- Codecs: MP3 (MPEG 1/2/2.5 Layer III) and ADTS AAC. The ADTS header gives
  the AAC profile (Main, LC, SSR, LTP). HE-AAC (SBR) has no ADTS flag, so
  the server checks the first frames for SBR data and then reports the profile
  as `HE-AAC`. This works for mono and stereo streams. Sample rate and channel
  count stay the core values from the ADTS header. Ogg, Opus and Vorbis sources
  are refused.
- CPU and memory: frames are parsed and muxed once per source, not per
  listener. The muxer reuses its buffers, so steady-state muxing allocates no
  memory per packet. Segment data is shared between listeners. The raw start
  burst keeps at most 64 KB of recent audio per live mount; each raw listener
  has a fixed queue of 384 frames (about 35 to 160 KB at 64 to 128 kbps,
  depending on the codec).
- The admin preview player uses [hls.js](https://github.com/video-dev/hls.js)
  1.5.20 (Apache-2.0). If `web/hls.min.js` is not present at build time, the
  page loads it from jsDelivr.
- The container runs as root because it writes `/config`. Mount `/config` to a
  host directory you control.
- Change the default passwords before opening the ports to the internet. It is
  best to put a TLS proxy (Caddy, nginx, Traefik) in front for HTTPS.
