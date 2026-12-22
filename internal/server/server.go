// Package server is the HTTP side of the app: the JSON API, the embedded
// UI, error pages and the middleware chain.
package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"runtime/debug"
	"strings"
	"time"

	"github.com/master2sid2/nginx-uri-checker/internal/i18n"
	"github.com/master2sid2/nginx-uri-checker/internal/logging"
	"github.com/master2sid2/nginx-uri-checker/internal/session"
	"github.com/master2sid2/nginx-uri-checker/internal/version"
)

// Options configures the server.
type Options struct {
	Static    fs.FS // the web/static tree
	Store     *session.Store
	Log       *slog.Logger
	Access    *logging.AccessLog
	MaxUpload int64 // bytes per upload request
	MaxFiles  int   // files per session
	MaxBytes  int64 // total config bytes per session
	// TrustProxy takes the client address from X-Forwarded-For / X-Real-IP.
	// With TrustedProxies set, only those peers are trusted, and they are
	// skipped when walking X-Forwarded-For from the right.
	TrustProxy     bool
	TrustedProxies []*net.IPNet
	RateLimit      float64 // API requests per second per client IP, 0 = off
	Intro          bool    // show the about/privacy dialog on the first visit
}

// Server serves the API and the UI.
type Server struct {
	opt     Options
	log     *slog.Logger
	errPage *template.Template
	index   []byte
	handler http.Handler
}

// New builds the server and its routes.
func New(opt Options) (*Server, error) {
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	s := &Server{opt: opt, log: opt.Log}
	idx, err := fs.ReadFile(opt.Static, "index.html")
	if err != nil {
		return nil, fmt.Errorf("index.html: %w", err)
	}
	intro := "0"
	if opt.Intro {
		intro = "1"
	}
	s.index = []byte(strings.NewReplacer(
		"{{VERSION}}", version.String()+"-"+i18n.Version,
		"{{APP_VERSION}}", html.EscapeString(version.String()),
		"{{INTRO}}", intro,
	).Replace(string(idx)))
	ep, err := fs.ReadFile(opt.Static, "error.html")
	if err != nil {
		return nil, fmt.Errorf("error.html: %w", err)
	}
	s.errPage, err = template.New("error").Parse(string(ep))
	if err != nil {
		return nil, fmt.Errorf("error.html: %w", err)
	}
	s.handler = s.routes()
	return s, nil
}

// Handler returns the root handler with all middleware.
func (s *Server) Handler() http.Handler { return s.handler }

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("GET /i18n/{file}", s.catalog)

	mux.HandleFunc("POST /api/session", s.newSession)
	mux.HandleFunc("GET /api/session", s.withSession(s.getSession))
	mux.HandleFunc("DELETE /api/session", s.withSession(s.deleteSession))

	mux.HandleFunc("GET /api/config", s.withSession(s.getConfig))
	mux.HandleFunc("DELETE /api/config", s.withSession(s.clearConfig))
	mux.HandleFunc("POST /api/config/upload", s.withSession(s.upload))
	mux.HandleFunc("POST /api/config/text", s.withSession(s.pasteText))
	mux.HandleFunc("POST /api/config/example", s.withSession(s.loadExample))
	mux.HandleFunc("GET /api/config/file", s.withSession(s.getFile))
	mux.HandleFunc("PUT /api/config/file", s.withSession(s.putFile))
	mux.HandleFunc("DELETE /api/config/file", s.withSession(s.deleteFile))
	mux.HandleFunc("PUT /api/config/entry", s.withSession(s.setEntry))
	mux.HandleFunc("GET /api/fs", s.withSession(s.getFS))
	mux.HandleFunc("PUT /api/fs", s.withSession(s.putFS))
	mux.HandleFunc("POST /api/trace", s.withSession(s.trace))
	mux.HandleFunc("POST /api/trace/batch", s.withSession(s.traceBatch))
	mux.HandleFunc("GET /api/workspace", s.withSession(s.getWorkspace))
	mux.HandleFunc("PUT /api/workspace", s.withSession(s.putWorkspace))
	mux.HandleFunc("GET /api/history", s.withSession(s.getHistory))
	mux.HandleFunc("DELETE /api/history", s.withSession(s.clearHistory))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		s.writeError(w, r, http.StatusNotFound, "not_found", "not found", nil)
	})

	assets, _ := fs.Sub(s.opt.Static, "assets")
	fileSrv := http.StripPrefix("/assets/", http.FileServerFS(assets))
	mux.Handle("GET /assets/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := fs.Stat(assets, strings.TrimPrefix(r.URL.Path, "/assets/")); err != nil || strings.HasSuffix(r.URL.Path, "/") {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("not found\n"))
			return
		}
		if r.URL.RawQuery != "" {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		fileSrv.ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/assets/favicon.svg", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/", s.page)

	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.writeError(w, r, http.StatusForbidden, "cross_origin", "cross-origin request denied", nil)
	}))
	var h http.Handler = mux
	h = cop.Handler(h)
	h = s.rateLimit(h)
	h = securityHeaders(h)
	h = s.recoverer(h)
	h = s.accessLog(h)
	return h
}

// page serves the single-page UI. Only "/" is a page; other paths get the
// UI with a 404 status so it shows its "not found" view.
func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		s.writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	if r.URL.Path != "/" {
		w.WriteHeader(http.StatusNotFound)
	}
	_, _ = w.Write(s.index)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	n, bytes, evicted := s.opt.Store.Stats()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version.String(), "sessions": n, "config_bytes": bytes, "evicted": evicted})
}

func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	lang := strings.TrimSuffix(r.PathValue("file"), ".json")
	b, ok := i18n.ClientCatalog(lang)
	if !ok {
		s.writeError(w, r, http.StatusNotFound, "not_found", "unknown language", nil)
		return
	}
	etag := `"` + i18n.Version + "-" + lang + `"`
	w.Header().Set("ETag", etag)
	if r.URL.Query().Get("v") != "" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(b)
}

// ---- middleware ----

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

var reqIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := r.Header.Get("X-Request-ID")
		if !reqIDRe.MatchString(id) {
			id = newID()
		}
		w.Header().Set("X-Request-ID", id)
		r.Header.Set("X-Request-ID", id)
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		ip := s.clientIP(r)
		if r.URL.Path == "/healthz" && (ip == "127.0.0.1" || ip == "::1") {
			return
		}
		// API queries carry config file names: keep them out of the log
		uri := r.URL.RequestURI()
		if strings.HasPrefix(r.URL.Path, "/api/") {
			uri = r.URL.EscapedPath()
		}
		s.opt.Access.Log(&logging.AccessEntry{
			Time: start, RemoteIP: ip, Method: r.Method, URI: uri, Proto: r.Proto,
			Status: sw.status, Bytes: sw.bytes, Referer: r.Referer(), UserAgent: r.UserAgent(),
		})
	})
}

// clientIP is the address of the visitor. Behind a trusted proxy it walks
// X-Forwarded-For from the right, because a client can put anything in the
// left part: the first address that is not a trusted proxy is the client.
func (s *Server) clientIP(r *http.Request) string {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	if !s.opt.TrustProxy {
		return peer
	}
	if len(s.opt.TrustedProxies) > 0 {
		if ip := net.ParseIP(peer); ip == nil || !inNets(ip, s.opt.TrustedProxies) {
			return peer
		}
	}
	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		parts := strings.Split(strings.Join(xff, ","), ",")
		client := ""
		for i := len(parts) - 1; i >= 0; i-- {
			ip := net.ParseIP(strings.TrimSpace(parts[i]))
			if ip == nil {
				break
			}
			client = ip.String()
			if !inNets(ip, s.opt.TrustedProxies) {
				break
			}
		}
		if client != "" {
			return client
		}
	}
	if ip := net.ParseIP(strings.TrimSpace(r.Header.Get("X-Real-IP"))); ip != nil {
		return ip.String()
	}
	return peer
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler { //nolint:errorlint // sentinel compared as in net/http
				panic(v)
			}
			s.log.Error("panic", "method", r.Method, "uri", r.URL.Path, "request_id", r.Header.Get("X-Request-ID"),
				"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			if sw, ok := w.(*statusWriter); ok && sw.status != 0 {
				return
			}
			s.writeError(w, r, http.StatusInternalServerError, "internal", "internal error", nil)
		}()
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// ---- errors ----

// wantsJSON reports whether the client gets JSON errors.
func wantsJSON(r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/i18n/") {
		return true
	}
	a := r.Header.Get("Accept")
	return strings.Contains(a, "application/json") && !strings.Contains(a, "text/html")
}

type apiError struct {
	Error   string `json:"error"`
	Code    string `json:"code"`
	Details any    `json:"details,omitempty"`
}

// writeError is the only way handlers report errors.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string, details any) {
	if wantsJSON(r) {
		writeJSON(w, status, apiError{Error: msg, Code: code, Details: details})
		return
	}
	s.renderErrorPage(w, r, status)
}

func (s *Server) renderErrorPage(w http.ResponseWriter, r *http.Request, status int) {
	lang := pickLang(r)
	key := fmt.Sprintf("errpage.%d", status)
	title := i18n.T(lang, key+".title")
	if title == key+".title" {
		key = "errpage.500"
		if status < 500 {
			key = "errpage.400"
		}
		title = i18n.T(lang, key+".title")
	}
	data := map[string]any{
		"Lang": lang, "Status": status, "Title": title, "Text": i18n.T(lang, key+".text"),
		"Back": i18n.T(lang, "errpage.back"), "Retry": i18n.T(lang, "errpage.retry"),
		"App": i18n.T(lang, "app.name"), "ShowRetry": status == 429 || status >= 500,
		"RequestID": "", "ReqLabel": i18n.T(lang, "errpage.request_id"), "Version": version.String() + "-" + i18n.Version,
	}
	if status >= 500 {
		data["RequestID"] = r.Header.Get("X-Request-ID")
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := s.errPage.Execute(w, data); err != nil {
		s.log.Warn("render error page", "error", err)
	}
}

func pickLang(r *http.Request) string {
	if c, err := r.Cookie("lang"); err == nil && i18n.Supported(c.Value) {
		return c.Value
	}
	for _, part := range strings.Split(r.Header.Get("Accept-Language"), ",") {
		tag, _, _ := strings.Cut(strings.TrimSpace(part), ";")
		base, _, _ := strings.Cut(strings.ToLower(tag), "-")
		if i18n.Supported(base) {
			return base
		}
	}
	return i18n.Default
}

// maxBytesError reports whether err comes from http.MaxBytesReader.
func maxBytesError(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}
