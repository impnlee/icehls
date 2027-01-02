package main

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/kardianos/service"
)

// appVersion can be set at build time with -ldflags "-X main.appVersion=x.y.z".
var appVersion = "1.14.0"

var logger = log.New(os.Stdout, "", log.LstdFlags)

func getLogger() *log.Logger {
	return logger
}

// serviceLogWriter sends log lines to the Windows event log or syslog.
type serviceLogWriter struct {
	l service.Logger
}

func (w serviceLogWriter) Write(p []byte) (int, error) {
	w.l.Infof("%s", strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

type program struct {
	srv *Server
}

func (p *program) Start(s service.Service) error {
	if !service.Interactive() {
		if sys, err := s.SystemLogger(nil); err == nil {
			logger.SetOutput(serviceLogWriter{l: sys})
		}
	}
	if p.srv == nil {
		return errors.New("server is not initialized")
	}
	go func() {
		if err := p.srv.Serve(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Printf("server stopped: %v", err)
		}
	}()
	return nil
}

func (p *program) Stop(s service.Service) error {
	if p.srv != nil {
		p.srv.Shutdown(5 * time.Second)
	}
	return nil
}

func main() {
	args := os.Args[1:]

	// Optional subcommand: run, install, uninstall, start, stop, restart, status, healthcheck, update.
	sub := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "run", "install", "uninstall", "start", "stop", "restart", "status", "healthcheck", "update":
			sub = args[0]
			args = args[1:]
		}
	}

	opts := parseFlags(args)
	if opts.showVersion {
		fmt.Println("impnlee Streaming Server", appVersion)
		return
	}
	if sub == "update" {
		os.Exit(runCLIUpdate())
	}
	cleanupOldExecutable()
	configPath := opts.configPath
	if configPath == "" {
		exe, err := os.Executable()
		if err != nil {
			exe = "."
		}
		configPath = filepath.Join(filepath.Dir(exe), "icehls.json")
	}
	if abs, err := filepath.Abs(configPath); err == nil {
		configPath = abs
	}

	// healthcheck checks the local /healthz endpoint and exits. It is used by
	// the Docker HEALTHCHECK and needs no shell or tools in the image.
	if sub == "healthcheck" {
		os.Exit(runHealthcheck(configPath))
	}

	svcConfig := &service.Config{
		Name:        "icehls",
		DisplayName: "impnlee Streaming Server",
		Description: "Icecast-style audio source to HLS streaming server",
		Arguments:   []string{"-config", configPath},
	}
	prg := &program{}
	svc, err := service.New(prg, svcConfig)
	if err != nil {
		fmt.Fprintln(os.Stderr, "service:", err)
		os.Exit(1)
	}

	switch sub {
	case "install", "uninstall", "start", "stop", "restart":
		if sub == "restart" {
			// When the server restarts itself after an update, give the HTTP
			// reply time to reach the admin page before the service stops.
			time.Sleep(1 * time.Second)
		}
		if err := service.Control(svc, sub); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", sub, err)
			// A detached restart helper has no console, so also write the error
			// to the Windows event log (where the service logs its messages).
			if sub == "restart" && !service.Interactive() {
				if sys, lerr := svc.SystemLogger(nil); lerr == nil {
					sys.Errorf("restart: %v", err)
				}
			}
			os.Exit(1)
		}
		fmt.Println("service", sub, "OK")
		return
	case "status":
		st, err := svc.Status()
		if err != nil {
			fmt.Fprintf(os.Stderr, "status: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("service status:", serviceStatusString(st))
		return
	}

	cfg, err := LoadConfig(configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(1)
	}
	// Command-line flags override the ports from the config file for this run.
	if opts.listen != "" {
		cfg.Listen = opts.listen
	}
	if opts.sourceListen != "" {
		cfg.SourceListen = opts.sourceListen
	}
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(1)
	}
	srv := NewServer(cfg, configPath, logger)
	srv.underService = !service.Interactive()
	srv.svc = svc
	prg.srv = srv

	if service.Interactive() {
		if cfg.SourcePassword == "changeme" || cfg.AdminPassword == "changeme" {
			logger.Printf("WARNING: default password in use. Change source_password and admin_password in %s", configPath)
		}
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		go func() {
			<-sigCh
			logger.Printf("shutting down")
			srv.Shutdown(5 * time.Second)
		}()
		if err := srv.Serve(); err != nil {
			logger.Printf("fatal: %v", err)
			os.Exit(1)
		}
		if srv.restarting.Load() {
			// The update goroutine is replacing this process. Keep it alive
			// until exec or restartProcess ends it.
			select {}
		}
		return
	}

	if err := svc.Run(); err != nil {
		logger.Printf("service error: %v", err)
		os.Exit(1)
	}
}

func runHealthcheck(configPath string) int {
	addr := ":8080"
	if _, err := os.Stat(configPath); err == nil {
		if cfg, err := LoadConfig(configPath); err == nil {
			addr = cfg.Listen
		}
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		host, port = "", "8080"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func serviceStatusString(st service.Status) string {
	switch st {
	case service.StatusRunning:
		return "running"
	case service.StatusStopped:
		return "stopped"
	default:
		return "unknown"
	}
}

type cliOptions struct {
	configPath   string
	listen       string
	sourceListen string
	showVersion  bool
}

// parseFlags handles -config, -listen, -source-listen and -version.
// Both -flag value and -flag=value forms work, with one or two dashes.
func parseFlags(args []string) cliOptions {
	var o cliOptions
	for i := 0; i < len(args); i++ {
		name, val, hasVal := strings.Cut(args[i], "=")
		name = strings.TrimLeft(name, "-")
		next := func() string {
			if hasVal {
				return val
			}
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch name {
		case "version":
			o.showVersion = true
		case "config":
			o.configPath = next()
		case "listen":
			o.listen = next()
		case "source-listen":
			o.sourceListen = next()
		}
	}
	return o
}
