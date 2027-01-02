package main

import (
	"bufio"
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"time"
)

const maxHeaderBytes = 32 * 1024

// acceptSources accepts raw TCP connections from Icecast source clients
// (BUTT, ffmpeg, liquidsoap, ...). The source protocol is handled directly
// so that both legacy "SOURCE /mount HTTP/1.0" and modern chunked
// "PUT /mount HTTP/1.1" work on the same port.
func (s *Server) acceptSources(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-s.stopCh:
				return
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				return // listener moved to a new port or the server is shutting down
			}
			if ne, ok := err.(net.Error); ok && ne.Temporary() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			s.log.Printf("source listener stopped: %v", err)
			return
		}
		s.trackConn(conn, true)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.trackConn(conn, false)
			defer conn.Close()
			s.handleSourceConn(conn)
		}()
	}
}

func (s *Server) trackConn(conn net.Conn, add bool) {
	s.connsMu.Lock()
	if add {
		s.conns[conn] = struct{}{}
	} else {
		delete(s.conns, conn)
	}
	s.connsMu.Unlock()
}

func readLine(br *bufio.Reader, limit int) (string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return "", err
	}
	if len(line) > limit {
		return "", errors.New("line too long")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func sourceResponse(conn net.Conn, proto string, code int, reason, body string) {
	v := "HTTP/1.0"
	if strings.HasPrefix(proto, "HTTP/1.1") {
		v = "HTTP/1.1"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %d %s\r\n", v, code, reason)
	if code == 401 {
		b.WriteString("WWW-Authenticate: Basic realm=\"Icecast2 Server\"\r\n")
	}
	if body != "" {
		b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(body))
	}
	b.WriteString("Connection: close\r\n\r\n")
	if body != "" {
		b.WriteString(body)
	}
	conn.Write([]byte(b.String()))
}

func parseBasicAuth(header string) (user, pass string, ok bool) {
	const prefix = "basic "
	if len(header) < len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return "", "", false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(header[len(prefix):]))
	if err != nil {
		return "", "", false
	}
	u, p, found := strings.Cut(string(raw), ":")
	if !found {
		return "", "", false
	}
	return u, p, true
}

// mountAuth returns the mount and the password expected for it.
func (s *Server) mountAuth(path string) (*Mount, string) {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	m := s.mounts[path]
	if m == nil {
		return nil, ""
	}
	pw := s.cfg.SourcePassword
	for _, mc := range s.cfg.Mounts {
		if mc.Path == path && mc.Password != "" {
			pw = mc.Password
			break
		}
	}
	return m, pw
}

// bufferedConn gives net/http the reader that already holds the request bytes.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	return c.r.Read(p)
}

// closeNotifyConn closes done when net/http closes the connection. This lets
// the one-connection listener wait until the request has fully finished.
type closeNotifyConn struct {
	net.Conn
	done chan struct{}
	once sync.Once
}

func (c *closeNotifyConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

// oneConnListener hands one connection to an http.Server, then waits for it to
// close before stopping the server.
type oneConnListener struct {
	conn     net.Conn
	accepted bool
	done     <-chan struct{}
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	if !l.accepted {
		l.accepted = true
		return l.conn, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *oneConnListener) Close() error   { return nil }
func (l *oneConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

// handleSourceConn serves Icecast source pushes (SOURCE or PUT) on the source
// port. Like Icecast, it also serves normal HTTP requests on that port, so an
// encoder can send /admin/metadata title updates to the same host and port
// that it pushes audio to.
func (s *Server) handleSourceConn(conn net.Conn) {
	br := bufio.NewReaderSize(conn, 64*1024)
	conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	head, _ := br.Peek(8)
	if bytes.HasPrefix(head, []byte("SOURCE ")) || bytes.HasPrefix(head, []byte("PUT ")) {
		s.handleSource(conn, br)
		return
	}

	conn.SetReadDeadline(time.Time{})
	done := make(chan struct{})
	cn := &closeNotifyConn{Conn: conn, done: done}
	srv := &http.Server{
		Handler:           s.mux,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       5 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	srv.SetKeepAlivesEnabled(false)
	_ = srv.Serve(&oneConnListener{conn: &bufferedConn{Conn: cn, r: br}, done: done})
}

func (s *Server) handleSource(conn net.Conn, br *bufio.Reader) {
	remote := conn.RemoteAddr().String()
	reqLine, err := readLine(br, 4096)
	if err != nil {
		return
	}
	parts := strings.Fields(reqLine)
	if len(parts) < 3 {
		return
	}
	method, target, proto := parts[0], parts[1], parts[2]
	if method != "SOURCE" && method != "PUT" {
		sourceResponse(conn, proto, 405, "Method Not Allowed", "use SOURCE or PUT\n")
		return
	}
	if i := strings.IndexAny(target, "?#"); i >= 0 {
		target = target[:i]
	}
	target = strings.TrimRight(target, "/")

	headers := map[string]string{}
	total := 0
	for {
		line, err := readLine(br, 8192)
		if err != nil {
			return
		}
		if line == "" {
			break
		}
		total += len(line)
		if total > maxHeaderBytes {
			sourceResponse(conn, proto, 431, "Request Header Fields Too Large", "headers too large\n")
			return
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			headers[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}

	m, expected := s.mountAuth(target)
	if m == nil {
		sourceResponse(conn, proto, 404, "Not Found", "mount point not found: "+target+"\n")
		return
	}
	_, pass, ok := parseBasicAuth(headers["authorization"])
	if !ok || subtle.ConstantTimeCompare([]byte(pass), []byte(expected)) != 1 {
		s.log.Printf("source rejected (bad password) mount=%s from=%s", target, remote)
		sourceResponse(conn, proto, 401, "Unauthorized", "invalid source password\n")
		return
	}

	ct := strings.ToLower(strings.TrimSpace(strings.Split(headers["content-type"], ";")[0]))
	switch ct {
	case "audio/ogg", "application/ogg", "audio/opus", "audio/vorbis":
		sourceResponse(conn, proto, 415, "Unsupported Media Type", "Ogg sources are not supported. Send MP3 (audio/mpeg) or ADTS AAC (audio/aac).\n")
		return
	}

	station := stationFromHeaders(headers)
	station.Title = headerFirst(headers, "icy-title", "ice-title")
	if err := m.StartSource("", remote, station); err != nil {
		sourceResponse(conn, proto, 409, "Conflict", err.Error()+"\n")
		return
	}
	defer m.StopSource()
	s.notifyTuneIn(target, station.Title)

	if strings.EqualFold(headers["expect"], "100-continue") {
		fmt.Fprintf(conn, "HTTP/1.1 100 Continue\r\n\r\n")
	}
	okLine := "HTTP/1.0 200 OK\r\n\r\n"
	if strings.HasPrefix(proto, "HTTP/1.1") {
		okLine = "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n"
	}
	if _, err := conn.Write([]byte(okLine)); err != nil {
		return
	}
	conn.SetReadDeadline(time.Time{})

	s.log.Printf("source connected mount=%s from=%s content-type=%s", target, remote, ct)

	var body io.Reader = br
	if strings.Contains(strings.ToLower(headers["transfer-encoding"]), "chunked") {
		body = httputil.NewChunkedReader(br)
	}

	codec := ""
	var probe aacProfileTracker
	buf := make([]byte, 0, 32*1024)
	tmp := make([]byte, 16*1024)
	started := time.Now()
	for {
		// Drop a dead encoder that stops sending. Sources send audio
		// continuously, so a 30 s read stall means the link is gone.
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		n, rerr := body.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			var ferr error
			buf, ferr = pumpFrames(m, &codec, &probe, buf)
			if ferr != nil {
				break
			}
			if len(buf) > 1<<20 {
				// No valid frames for a long time: drop the buffer.
				buf = buf[:0]
			}
		}
		if rerr != nil {
			break
		}
	}
	s.log.Printf("source disconnected mount=%s from=%s codec=%s duration=%s", target, remote, strings.ToUpper(codec), time.Since(started).Round(time.Second))
}

// headerFirst returns the first non-empty header among keys.
func headerFirst(headers map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(headers[k]); v != "" {
			return v
		}
	}
	return ""
}

// stationFromHeaders reads station metadata from ICY / Ice source headers.
func stationFromHeaders(headers map[string]string) StationInfo {
	return StationInfo{
		Name:        headerFirst(headers, "icy-name", "ice-name"),
		Description: headerFirst(headers, "icy-description", "ice-description"),
		Genre:       headerFirst(headers, "icy-genre", "ice-genre"),
		URL:         headerFirst(headers, "icy-url", "ice-url"),
	}
}

// pumpFrames consumes complete audio frames from buf and feeds them to the
// mount. It returns the unconsumed tail. A non-nil error means the source
// must stop (for example the mount was removed).
func pumpFrames(m *Mount, codec *string, probe *aacProfileTracker, buf []byte) ([]byte, error) {
	for len(buf) > 0 {
		if *codec == "" {
			// Skip an ID3v2 tag at the start of the stream.
			if len(buf) >= 10 && string(buf[:3]) == "ID3" {
				size := int(buf[6]&0x7F)<<21 | int(buf[7]&0x7F)<<14 | int(buf[8]&0x7F)<<7 | int(buf[9]&0x7F)
				total := 10 + size
				if total > 1<<20 {
					buf = buf[1:]
					continue
				}
				if len(buf) < total {
					return buf, nil
				}
				buf = buf[total:]
				continue
			}
			if len(buf) < 7 {
				return buf, nil
			}
			c := detectCodec(buf)
			if c == "" {
				i := bytes.IndexByte(buf[1:], 0xFF)
				if i < 0 {
					return buf[:0], nil
				}
				buf = buf[i+1:]
				continue
			}
			*codec = c
			profile := ""
			if c == "aac" {
				_, _, _, _, _, profile, _ = parseADTSHeader(buf)
			}
			m.logCodec(c, profile)
			continue
		}

		var fl, samples, sr, br, ch int
		var profile string
		var ok bool
		if *codec == "aac" {
			fl, samples, sr, br, ch, profile, ok = parseADTSHeader(buf)
		} else {
			fl, samples, sr, br, ch, ok = parseMP3Header(buf)
		}
		if !ok {
			need := 4
			if *codec == "aac" {
				need = 7
			}
			i := 1
			for ; i+need <= len(buf); i++ {
				var ok2 bool
				if *codec == "aac" {
					_, _, _, _, _, _, ok2 = parseADTSHeader(buf[i:])
				} else {
					_, _, _, _, _, ok2 = parseMP3Header(buf[i:])
				}
				if ok2 {
					break
				}
			}
			if i+need > len(buf) {
				if len(buf) > need-1 {
					buf = append(buf[:0], buf[len(buf)-(need-1):]...)
				}
				return buf, nil
			}
			buf = buf[i:]
			continue
		}
		if len(buf) < fl {
			return buf, nil
		}
		if *codec == "aac" {
			hdrLen := 7
			if buf[1]&0x01 == 0 {
				hdrLen = 9 // CRC present
			}
			var changed bool
			profile, changed = probe.feed(profile, ch, buf[hdrLen:fl])
			if changed {
				m.logCodec(*codec, profile)
			}
		}
		if err := m.Feed(AudioFrame{Data: buf[:fl], Samples: samples, SampleRate: sr, Bitrate: br, Channels: ch, Codec: *codec, Profile: profile}); err != nil {
			return buf, err
		}
		buf = buf[fl:]
	}
	return buf, nil
}

func (m *Mount) logCodec(codec, profile string) {
	m.mu.Lock()
	removed := m.removed
	path := m.cfg.Path
	m.mu.Unlock()
	if !removed {
		label := strings.ToUpper(codec)
		switch profile {
		case "HE-AAC":
			label = "HE-AAC"
		case "":
		default:
			label += "-" + strings.ToUpper(profile)
		}
		getLogger().Printf("source mount=%s detected codec=%s", path, label)
	}
}
