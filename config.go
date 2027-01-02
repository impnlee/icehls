package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// MountConfig describes one Icecast mount point and its HLS output.
type MountConfig struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Password    string `json:"password,omitempty"` // optional override of the global source password
}

// HLSConfig controls segmenting and the playlist window.
type HLSConfig struct {
	SegmentDuration float64 `json:"segment_duration"` // seconds, 1..15
	PlaylistSize    int     `json:"playlist_size"`    // segments in the playlist, 3..30
}

// Config is the on-disk configuration (icehls.json).
type Config struct {
	Listen         string        `json:"listen"`
	SourceListen   string        `json:"source_listen"`
	SourcePassword string        `json:"source_password"`
	AdminPassword  string        `json:"admin_password"`
	Mounts         []MountConfig `json:"mounts"`
	HLS            HLSConfig     `json:"hls"`
	TrustedProxies []string      `json:"trusted_proxies,omitempty"` // extra IPs or CIDRs to trust; Cloudflare and loopback are built in
	UpdateCheck    bool          `json:"update_check"`              // check GitHub for new versions
	AutoUpdate     bool          `json:"auto_update"`               // install new versions and restart
	ListenerLookup bool          `json:"listener_lookup"`           // look up listener IP location and ISP for the admin page
	TuneIn         TuneInConfig  `json:"tunein"`                    // optional TuneIn now playing updates
}

func DefaultConfig() *Config {
	return &Config{
		Listen:         ":8080",
		SourceListen:   ":8000",
		SourcePassword: "changeme",
		AdminPassword:  "changeme",
		Mounts: []MountConfig{
			{Path: "/stream", Name: "Main stream"},
		},
		HLS:            HLSConfig{SegmentDuration: 2, PlaylistSize: 10},
		UpdateCheck:    true,
		ListenerLookup: true,
	}
}

// Normalize fills zero values with defaults and cleans up mount paths.
func (c *Config) Normalize() {
	if strings.TrimSpace(c.Listen) == "" {
		c.Listen = ":8080"
	}
	if strings.TrimSpace(c.SourceListen) == "" {
		c.SourceListen = ":8000"
	}
	if c.HLS.SegmentDuration == 0 {
		c.HLS.SegmentDuration = 2
	}
	if c.HLS.PlaylistSize == 0 {
		c.HLS.PlaylistSize = 10
	}
	if c.Mounts == nil {
		c.Mounts = []MountConfig{}
	}
	c.TuneIn.Normalize()
	if len(c.TrustedProxies) > 0 {
		clean := make([]string, 0, len(c.TrustedProxies))
		seen := map[string]bool{}
		for _, raw := range c.TrustedProxies {
			s := strings.TrimSpace(raw)
			if s == "" || seen[s] {
				continue
			}
			seen[s] = true
			clean = append(clean, s)
		}
		c.TrustedProxies = clean
		if len(clean) == 0 {
			c.TrustedProxies = nil
		}
	}
	for i := range c.Mounts {
		p := strings.TrimSpace(c.Mounts[i].Path)
		if p != "" && !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		p = strings.TrimRight(p, "/")
		c.Mounts[i].Path = p
		c.Mounts[i].Name = strings.TrimSpace(c.Mounts[i].Name)
		if c.Mounts[i].Name == "" {
			c.Mounts[i].Name = strings.TrimPrefix(p, "/")
		}
		c.Mounts[i].Description = strings.TrimSpace(c.Mounts[i].Description)
	}
}

var mountPathRe = regexp.MustCompile(`^/[A-Za-z0-9_.-]+$`)

func checkListenAddr(field, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s: %q is not a valid host:port address", field, addr)
	}
	_ = host
	if port == "" {
		return fmt.Errorf("%s: port is missing in %q", field, addr)
	}
	return nil
}

// Validate checks the configuration and returns a readable error.
func (c *Config) Validate() error {
	if err := checkListenAddr("listen", c.Listen); err != nil {
		return err
	}
	if err := checkListenAddr("source_listen", c.SourceListen); err != nil {
		return err
	}
	if c.Listen == c.SourceListen {
		return errors.New("listen and source_listen must use different ports")
	}
	if c.SourcePassword == "" {
		return errors.New("source_password must not be empty")
	}
	if c.AdminPassword == "" {
		return errors.New("admin_password must not be empty")
	}
	if c.HLS.SegmentDuration < 1 || c.HLS.SegmentDuration > 15 {
		return errors.New("hls.segment_duration must be between 1 and 15 seconds")
	}
	if c.HLS.PlaylistSize < 3 || c.HLS.PlaylistSize > 30 {
		return errors.New("hls.playlist_size must be between 3 and 30")
	}
	for i, raw := range c.TrustedProxies {
		if _, err := parseProxyPrefix(raw); err != nil {
			return fmt.Errorf("trusted_proxies[%d] %q is not a valid IP address or CIDR range", i, raw)
		}
	}
	seen := map[string]bool{}
	for i, m := range c.Mounts {
		if !mountPathRe.MatchString(m.Path) {
			return fmt.Errorf("mounts[%d].path %q is invalid: use one segment like /stream (letters, digits, _ . -)", i, m.Path)
		}
		if seen[m.Path] {
			return fmt.Errorf("mount path %q is used more than once", m.Path)
		}
		seen[m.Path] = true
		if len(m.Password) > 200 {
			return fmt.Errorf("mounts[%d].password is too long", i)
		}
	}
	if err := c.TuneIn.validate(); err != nil {
		return err
	}
	if c.TuneIn.Mount != "" && !seen[c.TuneIn.Mount] {
		return fmt.Errorf("tunein.mount %q is not a configured mount", c.TuneIn.Mount)
	}
	return nil
}

func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		cfg := DefaultConfig()
		if err := SaveConfig(path, cfg); err != nil {
			return nil, err
		}
		return cfg, nil
	}
	cfg := DefaultConfig()
	// Start from defaults so missing fields keep sane values.
	cfg.Mounts = nil
	cfg.HLS = HLSConfig{}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

func SaveConfig(path string, cfg *Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".impnlee-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		// Not supported on every platform; ignore.
		_ = err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// Clone returns a deep copy of the config.
func (c *Config) Clone() *Config {
	cp := *c
	cp.Mounts = append([]MountConfig(nil), c.Mounts...)
	cp.TrustedProxies = append([]string(nil), c.TrustedProxies...)
	return &cp
}
