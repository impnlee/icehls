package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kardianos/service"
)

const (
	updateRepo       = "impnlee/icehls"
	defaultUpdateAPI = "https://api.github.com"
	maxReleaseBytes  = 2 << 20
	maxDownloadBytes = 128 << 20
	maxBinaryBytes   = 256 << 20
)

type releaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

type releaseInfo struct {
	TagName     string         `json:"tag_name"`
	HTMLURL     string         `json:"html_url"`
	PublishedAt string         `json:"published_at"`
	Draft       bool           `json:"draft"`
	Prerelease  bool           `json:"prerelease"`
	Assets      []releaseAsset `json:"assets"`
}

type updateStatus struct {
	Current      string `json:"current_version"`
	Latest       string `json:"latest_version"`
	Available    bool   `json:"update_available"`
	ReleaseURL   string `json:"release_url,omitempty"`
	PublishedAt  string `json:"published_at,omitempty"`
	Asset        string `json:"asset,omitempty"`
	CheckEnabled bool   `json:"check_enabled"`
	AutoUpdate   bool   `json:"auto_update"`
	CheckedAt    string `json:"checked_at,omitempty"`
	Error        string `json:"error,omitempty"`
	Installing   bool   `json:"installing"`
}

type updater struct {
	log    *log.Logger
	client *http.Client

	mu         sync.Mutex
	latest     *releaseInfo
	checkedAt  time.Time
	lastErr    string
	installing bool
}

func newUpdater(l *log.Logger) *updater {
	return &updater{log: l, client: &http.Client{Timeout: 2 * time.Minute}}
}

// updateAPIBase returns the GitHub API base URL. IMPNLEE_UPDATE_API can point
// it at a mirror or a test server.
func updateAPIBase() string {
	if b := strings.TrimSpace(os.Getenv("IMPNLEE_UPDATE_API")); b != "" {
		return strings.TrimRight(b, "/")
	}
	return defaultUpdateAPI
}

func assetNameFor(goos, goarch string) string {
	return "icehls-" + goos + "-" + goarch + ".zip"
}

func executableNameFor(goos string) string {
	if goos == "windows" {
		return "icehls.exe"
	}
	return "icehls"
}

func parseVersion(v string) []int {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimPrefix(v, "V")
	if i := strings.IndexAny(v, "-+ "); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			break
		}
		out = append(out, n)
	}
	return out
}

// isNewerVersion reports true when latest is newer than current.
func isNewerVersion(latest, current string) bool {
	l := parseVersion(latest)
	c := parseVersion(current)
	if len(l) == 0 {
		return false
	}
	n := len(l)
	if len(c) > n {
		n = len(c)
	}
	for i := 0; i < n; i++ {
		var lv, cv int
		if i < len(l) {
			lv = l[i]
		}
		if i < len(c) {
			cv = c[i]
		}
		if lv != cv {
			return lv > cv
		}
	}
	return false
}

func (u *updater) fetchLatest(ctx context.Context) (*releaseInfo, error) {
	url := updateAPIBase() + "/repos/" + updateRepo + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "impnlee Streaming Server/"+appVersion)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errors.New("no published release found")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned %s", resp.Status)
	}
	var rel releaseInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxReleaseBytes)).Decode(&rel); err != nil {
		return nil, fmt.Errorf("decode release: %w", err)
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return nil, errors.New("release has no version tag")
	}
	return &rel, nil
}

// check fetches the latest release and stores the result.
func (u *updater) check(ctx context.Context) updateStatus {
	rel, err := u.fetchLatest(ctx)
	u.mu.Lock()
	u.checkedAt = time.Now()
	if err != nil {
		u.lastErr = err.Error()
	} else {
		u.latest = rel
		u.lastErr = ""
	}
	u.mu.Unlock()
	return u.snapshot(false, false)
}

func (u *updater) needsCheck(maxAge time.Duration) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.checkedAt.IsZero() || time.Since(u.checkedAt) > maxAge
}

func (u *updater) snapshot(checkEnabled, autoEnabled bool) updateStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	st := updateStatus{
		Current:      appVersion,
		CheckEnabled: checkEnabled,
		AutoUpdate:   autoEnabled,
		Error:        u.lastErr,
		Installing:   u.installing,
	}
	if !u.checkedAt.IsZero() {
		st.CheckedAt = u.checkedAt.UTC().Format(time.RFC3339)
	}
	if u.latest != nil {
		st.Latest = strings.TrimPrefix(u.latest.TagName, "v")
		st.ReleaseURL = u.latest.HTMLURL
		st.PublishedAt = u.latest.PublishedAt
		st.Available = isNewerVersion(u.latest.TagName, appVersion)
		st.Asset = assetNameFor(runtime.GOOS, runtime.GOARCH)
	}
	return st
}

func (u *updater) latestRelease() *releaseInfo {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.latest
}

func (u *updater) setInstalling(v bool) {
	u.mu.Lock()
	u.installing = v
	u.mu.Unlock()
}

// install downloads the release asset for this OS and CPU type, checks its
// checksum when checksums.txt is attached, and replaces the running binary.
func (u *updater) install(ctx context.Context, rel *releaseInfo) (string, error) {
	if rel == nil {
		return "", errors.New("no release information")
	}
	u.mu.Lock()
	if u.installing {
		u.mu.Unlock()
		return "", errors.New("an update is already in progress")
	}
	u.installing = true
	u.mu.Unlock()
	defer u.setInstalling(false)

	name := assetNameFor(runtime.GOOS, runtime.GOARCH)
	var asset, checksums *releaseAsset
	for i := range rel.Assets {
		a := &rel.Assets[i]
		switch a.Name {
		case name:
			asset = a
		case "checksums.txt":
			checksums = a
		}
	}
	if asset == nil {
		return "", fmt.Errorf("release %s has no build for %s/%s (%s)", rel.TagName, runtime.GOOS, runtime.GOARCH, name)
	}
	zipData, err := u.download(ctx, asset.URL, maxDownloadBytes)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", name, err)
	}
	if checksums != nil {
		sumData, err := u.download(ctx, checksums.URL, maxReleaseBytes)
		if err != nil {
			return "", fmt.Errorf("download checksums: %w", err)
		}
		want := checksumFor(sumData, name)
		if want == "" {
			return "", fmt.Errorf("checksums.txt has no entry for %s", name)
		}
		got := sha256.Sum256(zipData)
		if !strings.EqualFold(want, hex.EncodeToString(got[:])) {
			return "", fmt.Errorf("checksum mismatch for %s", name)
		}
	}
	bin, err := binaryFromZip(zipData, executableNameFor(runtime.GOOS))
	if err != nil {
		return "", err
	}
	exe, err := executablePath()
	if err != nil {
		return "", err
	}
	tmp, err := writeUpdateTemp(exe, bin)
	if err != nil {
		return "", err
	}
	if err := replaceExecutable(tmp, exe); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("cannot replace %s: %w", exe, err)
	}
	return exe, nil
}

func (u *updater) download(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "impnlee Streaming Server/"+appVersion)
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("file is too large")
	}
	return data, nil
}

func checksumFor(data []byte, name string) string {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 {
			f := strings.TrimPrefix(fields[1], "*")
			if f == name || filepath.Base(f) == name {
				return fields[0]
			}
		}
	}
	return ""
}

func binaryFromZip(data []byte, name string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("open update zip: %w", err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || filepath.Base(f.Name) != name {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		bin, err := io.ReadAll(io.LimitReader(rc, maxBinaryBytes+1))
		rc.Close()
		if err != nil {
			return nil, err
		}
		if int64(len(bin)) > maxBinaryBytes {
			return nil, errors.New("update binary is too large")
		}
		if len(bin) == 0 {
			return nil, errors.New("update binary is empty")
		}
		return bin, nil
	}
	return nil, fmt.Errorf("update zip has no %s file", name)
}

func executablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return exe, nil
}

func writeUpdateTemp(exe string, bin []byte) (string, error) {
	dir := filepath.Dir(exe)
	f, err := os.CreateTemp(dir, ".impnlee-update-*")
	if err != nil {
		return "", fmt.Errorf("cannot write next to %s: %w", exe, err)
	}
	name := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(name)
		}
	}()
	if _, err := f.Write(bin); err != nil {
		return "", err
	}
	if err := f.Chmod(0o755); err != nil && runtime.GOOS != "windows" {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	ok = true
	return name, nil
}

// runCLIUpdate implements the "update" subcommand: check GitHub and install a
// newer release over the current executable.
func runCLIUpdate() int {
	u := newUpdater(logger)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	rel, err := u.fetchLatest(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "update check:", err)
		return 1
	}
	if !isNewerVersion(rel.TagName, appVersion) {
		fmt.Printf("impnlee Streaming Server %s is up to date (latest release %s)\n", appVersion, rel.TagName)
		return 0
	}
	version := strings.TrimPrefix(rel.TagName, "v")
	fmt.Printf("Updating impnlee Streaming Server %s to %s ...\n", appVersion, version)
	exe, err := u.install(ctx, rel)
	if err != nil {
		fmt.Fprintln(os.Stderr, "update failed:", err)
		return 1
	}
	fmt.Printf("Installed %s at %s\n", version, exe)
	return 0
}

/* ---------- server side ---------- */

func (s *Server) updateFlags() (check, auto bool) {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg.UpdateCheck, s.cfg.AutoUpdate
}

func (s *Server) updateLoop() {
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-timer.C:
			s.backgroundUpdateCheck()
			timer.Reset(6 * time.Hour)
		}
	}
}

func (s *Server) backgroundUpdateCheck() {
	check, auto := s.updateFlags()
	if !check && !auto {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st := s.upd.check(ctx)
	if st.Error != "" {
		s.log.Printf("update check failed: %s", st.Error)
		return
	}
	if !st.Available {
		return
	}
	s.log.Printf("update available: %s (running %s)", st.Latest, appVersion)
	if auto {
		s.installUpdateNow()
	}
}

func (s *Server) updateStatusForAPI() updateStatus {
	check, auto := s.updateFlags()
	if check && s.upd.needsCheck(5*time.Minute) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		s.upd.check(ctx)
		cancel()
	}
	return s.upd.snapshot(check, auto)
}

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.updateStatusForAPI())
	case http.MethodPost:
		var req struct {
			Action string `json:"action"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req)
		}
		switch strings.ToLower(strings.TrimSpace(req.Action)) {
		case "", "check":
			ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
			check, auto := s.updateFlags()
			st := s.upd.check(ctx)
			cancel()
			st.CheckEnabled, st.AutoUpdate = check, auto
			writeJSON(w, http.StatusOK, st)
		case "install":
			s.handleUpdateInstall(w, r)
		default:
			writeJSONError(w, http.StatusBadRequest, "unknown action: use check or install")
		}
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleUpdateInstall(w http.ResponseWriter, r *http.Request) {
	// Refresh the release data if it is missing or old.
	if s.upd.latestRelease() == nil || s.upd.needsCheck(1*time.Minute) {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		s.upd.check(ctx)
		cancel()
	}
	rel := s.upd.latestRelease()
	if rel == nil || !isNewerVersion(rel.TagName, appVersion) {
		writeJSONError(w, http.StatusConflict, "impnlee Streaming Server is already up to date")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	exe, err := s.upd.install(ctx, rel)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "update failed: "+err.Error())
		return
	}
	version := strings.TrimPrefix(rel.TagName, "v")
	s.log.Printf("updated impnlee Streaming Server to %s (%s)", version, exe)
	s.startRestart(w,
		"Update installed. The server restarts now.",
		"Update installed. The impnlee Streaming Server Windows service restarts now.",
		"Update installed, but impnlee Streaming Server could not restart the Windows service automatically. Restart the impnlee Streaming Server Windows service by hand to use version "+version+".",
		map[string]any{"version": version})
}

// installUpdateNow is used by the automatic update check.
func (s *Server) installUpdateNow() {
	rel := s.upd.latestRelease()
	if rel == nil || !isNewerVersion(rel.TagName, appVersion) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	exe, err := s.upd.install(ctx, rel)
	if err != nil {
		s.log.Printf("automatic update failed: %v", err)
		return
	}
	version := strings.TrimPrefix(rel.TagName, "v")
	s.log.Printf("updated impnlee Streaming Server to %s (%s)", version, exe)
	if s.windowsServiceMode() {
		s.restartWindowsService()
		return
	}
	go func() {
		time.Sleep(600 * time.Millisecond)
		s.restartServer()
	}()
}

// windowsServiceMode reports whether impnlee Streaming Server runs as a Windows service.
func (s *Server) windowsServiceMode() bool {
	return runtime.GOOS == "windows" && s.underService
}

// restartWindowsService starts a helper that stops and starts the impnlee
// Streaming Server Windows service. A service process exits when Windows stops it, so it cannot
// start itself again. It returns false and logs the manual restart instruction
// when the helper cannot start. It never starts a new process outside the
// service manager.
func (s *Server) restartWindowsService() bool {
	fail := func(err error) bool {
		s.log.Printf("automatic service restart failed: %v. Restart the impnlee Streaming Server Windows service by hand.", err)
		return false
	}
	if s.svc == nil {
		return fail(errors.New("service manager is not available"))
	}
	st, err := s.svc.Status()
	if err != nil {
		return fail(fmt.Errorf("cannot read the service state: %w", err))
	}
	if st != service.StatusRunning {
		return fail(errors.New("the impnlee Streaming Server service is not running"))
	}
	exe, err := executablePath()
	if err != nil {
		return fail(fmt.Errorf("cannot find the program file: %w", err))
	}
	if err := startRestartHelper(exe); err != nil {
		return fail(fmt.Errorf("cannot start the restart helper: %w", err))
	}
	s.log.Printf("restarting the impnlee Streaming Server Windows service")
	return true
}

// startRestart replies to an admin request, then restarts the server so the
// reply reaches the page first. On a Windows service the helper restarts the
// service instead. extra fields are added to the JSON reply.
func (s *Server) startRestart(w http.ResponseWriter, okMsg, serviceMsg, failMsg string, extra map[string]any) {
	msg, restarting := okMsg, true
	serviceMode := s.windowsServiceMode()
	if serviceMode {
		if s.restartWindowsService() {
			msg = serviceMsg
		} else {
			msg = failMsg
			restarting = false
		}
	}
	reply := map[string]any{"ok": true, "message": msg, "restarting": restarting}
	for k, v := range extra {
		reply[k] = v
	}
	writeJSON(w, http.StatusOK, reply)
	if restarting && !serviceMode {
		go func() {
			time.Sleep(600 * time.Millisecond)
			s.restartServer()
		}()
	}
}

// handleRestart restarts the server from the admin page (POST /api/restart).
func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.log.Printf("restart requested by %s", s.clientIP(r))
	s.startRestart(w,
		"Restarting the server now.",
		"The impnlee Streaming Server Windows service restarts now.",
		"impnlee Streaming Server could not restart the Windows service automatically. Restart the impnlee Streaming Server Windows service by hand.",
		nil)
}

// restartServer stops the listeners and starts a new server process with the
// same arguments and config.
func (s *Server) restartServer() {
	exe, err := executablePath()
	if err != nil {
		s.log.Printf("restart failed: %v", err)
		return
	}
	if !s.restarting.CompareAndSwap(false, true) {
		return
	}
	s.log.Printf("restarting the server")
	s.Shutdown(3 * time.Second)
	if err := restartProcess(exe, os.Args); err != nil {
		s.log.Printf("restart failed: %v. Start impnlee Streaming Server again.", err)
		os.Exit(1)
	}
}
