// Command nginx-uri-checker serves a web UI that explains how nginx would
// handle a request with a given configuration.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/master2sid2/nginx-uri-checker/internal/logging"
	"github.com/master2sid2/nginx-uri-checker/internal/server"
	"github.com/master2sid2/nginx-uri-checker/internal/session"
	"github.com/master2sid2/nginx-uri-checker/internal/version"
	"github.com/master2sid2/nginx-uri-checker/web"
)

const envPrefix = "NGINX_URI_CHECKER_"

type config struct {
	listen          string
	staticDir       string
	trustProxy      bool
	sessionTTL      time.Duration
	maxSessions     int
	maxUploadMB     int
	maxFiles        int
	maxConfigMB     int
	logFile         string
	logLevel        string
	logFormat       string
	accessLog       string
	accessLogFormat string
}

func envName(flagName string) string {
	return envPrefix + strings.ToUpper(strings.ReplaceAll(flagName, "-", "_"))
}

func envStr(name, def string) string {
	if v, ok := os.LookupEnv(envName(name)); ok {
		return v
	}
	return def
}

func envInt(name string, def int) int {
	if v, ok := os.LookupEnv(envName(name)); ok {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
		fmt.Fprintf(os.Stderr, "invalid %s=%q, using %d\n", envName(name), v, def)
	}
	return def
}

func envBool(name string, def bool) bool {
	if v, ok := os.LookupEnv(envName(name)); ok {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

func envDur(name string, def time.Duration) time.Duration {
	if v, ok := os.LookupEnv(envName(name)); ok {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
		fmt.Fprintf(os.Stderr, "invalid %s=%q, using %s\n", envName(name), v, def)
	}
	return def
}

func parseFlags(args []string) (*config, error) {
	c := &config{}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	str := func(p *string, name, def, help string) {
		fs.StringVar(p, name, envStr(name, def), help+" [$"+envName(name)+"]")
	}
	num := func(p *int, name string, def int, help string) {
		fs.IntVar(p, name, envInt(name, def), help+" [$"+envName(name)+"]")
	}
	str(&c.listen, "listen", ":8095", "listen address")
	str(&c.staticDir, "static-dir", "", "serve the UI from this directory instead of the embedded copy (development)")
	fs.BoolVar(&c.trustProxy, "trust-proxy", envBool("trust-proxy", false), "trust X-Forwarded-For / X-Real-IP [$"+envName("trust-proxy")+"]")
	fs.DurationVar(&c.sessionTTL, "session-ttl", envDur("session-ttl", 2*time.Hour), "idle lifetime of a session [$"+envName("session-ttl")+"]")
	num(&c.maxSessions, "max-sessions", 500, "maximum number of live sessions")
	num(&c.maxUploadMB, "max-upload-mb", 32, "maximum upload size in MiB")
	num(&c.maxFiles, "max-files", 3000, "maximum number of config files per session")
	num(&c.maxConfigMB, "max-config-mb", 64, "maximum total config size per session in MiB")
	str(&c.logFile, "log-file", "stderr", "application log: stdout, stderr, off or a file path")
	str(&c.logLevel, "log-level", "info", "log level: debug, info, warn, error")
	str(&c.logFormat, "log-format", "text", "log format: text or json")
	str(&c.accessLog, "access-log", "stdout", "access log: stdout, stderr, off or a file path")
	str(&c.accessLogFormat, "access-log-format", "text", "access log format: text or json")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	switch {
	case c.sessionTTL < time.Minute:
		return nil, errors.New("-session-ttl must be at least 1m")
	case c.maxSessions < 1:
		return nil, errors.New("-max-sessions must be positive")
	case c.maxUploadMB < 1 || c.maxConfigMB < 1 || c.maxFiles < 1:
		return nil, errors.New("-max-upload-mb, -max-config-mb and -max-files must be positive")
	}
	return c, nil
}

func main() {
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		os.Exit(serve(args))
	case "healthcheck":
		os.Exit(healthcheck())
	case "version":
		fmt.Println(version.String())
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (want serve, healthcheck or version)\n", cmd)
		os.Exit(2)
	}
}

func healthcheck() int {
	listen := envStr("listen", ":8095")
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bad listen address:", err)
		return 1
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "status", resp.StatusCode)
		return 1
	}
	return 0
}

func serve(args []string) int {
	c, err := parseFlags(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}
	outs := logging.NewOutputs()
	defer func() { _ = outs.Close() }()
	appOut, err := outs.Open(c.logFile, logging.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	log, err := logging.NewAppLogger(appOut, c.logLevel, c.logFormat)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}
	slog.SetDefault(log)
	accOut, err := outs.Open(c.accessLog, logging.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	access, err := logging.NewAccessLog(accOut, c.accessLogFormat)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}

	static := web.Static()
	if c.staticDir != "" {
		static = os.DirFS(c.staticDir)
	}
	store := session.NewStore(c.sessionTTL, c.maxSessions)
	srv, err := server.New(server.Options{
		Static: static, Store: store, Log: log, Access: access, TrustProxy: c.trustProxy,
		MaxUpload: int64(c.maxUploadMB) << 20, MaxFiles: c.maxFiles, MaxBytes: int64(c.maxConfigMB) << 20,
	})
	if err != nil {
		log.Error("init", "error", err)
		return 1
	}

	ln, err := net.Listen("tcp", c.listen)
	if err != nil {
		log.Error("listen", "addr", c.listen, "error", err)
		return 1
	}
	hs := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	log.Info("starting", "version", version.String(), "listen", ln.Addr().String(), "app_log", appOut.Name(),
		"access_log", accOut.Name(), "session_ttl", c.sessionTTL.String(), "static_dir", c.staticDir)

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if n := store.Sweep(); n > 0 {
					log.Debug("sessions expired", "count", n)
				}
			}
		}
	}()

	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	for {
		select {
		case err := <-errc:
			if !errors.Is(err, http.ErrServerClosed) {
				log.Error("serve", "error", err)
				return 1
			}
			return 0
		case s := <-sig:
			if s == syscall.SIGHUP {
				if err := outs.Reopen(); err != nil {
					log.Error("reopen logs", "error", err)
				} else {
					log.Info("log files reopened")
				}
				continue
			}
			log.Info("shutting down", "signal", s.String())
			sctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			go func() {
				<-sig
				log.Warn("forced exit")
				os.Exit(1)
			}()
			err := hs.Shutdown(sctx)
			cancel()
			if err != nil {
				log.Error("shutdown", "error", err)
				return 1
			}
			return 0
		}
	}
}
