package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/master2sid2/nginx-uri-checker/internal/logging"
	"github.com/master2sid2/nginx-uri-checker/internal/session"
	"github.com/master2sid2/nginx-uri-checker/web"
)

func newTestServer(t *testing.T) (*Server, *session.Store) {
	t.Helper()
	store := session.NewStore(time.Hour, 10)
	acc, _ := logging.NewAccessLog(io.Discard, "text")
	s, err := New(Options{Static: web.Static(), Store: store, Access: acc, MaxUpload: 4 << 20, MaxFiles: 50, MaxBytes: 4 << 20})
	if err != nil {
		t.Fatal(err)
	}
	return s, store
}

func do(t *testing.T, h http.Handler, method, path, sid string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if sid != "" {
		req.Header.Set(SessionHeader, sid)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func newSID(t *testing.T, h http.Handler) string {
	t.Helper()
	w := do(t, h, "POST", "/api/session", "", map[string]any{})
	if w.Code != http.StatusCreated {
		t.Fatalf("session: %d %s", w.Code, w.Body)
	}
	var v struct{ ID string }
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	return v.ID
}

func TestSessionLifecycle(t *testing.T) {
	s, _ := newTestServer(t)
	h := s.Handler()
	if w := do(t, h, "GET", "/api/config", "nope", nil); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "session_expired") {
		t.Fatalf("unknown session: %d %s", w.Code, w.Body)
	}
	sid := newSID(t, h)
	if w := do(t, h, "POST", "/api/config/text", sid, map[string]string{"text": "location / { return 200 hi; }"}); w.Code != http.StatusOK {
		t.Fatalf("paste: %d %s", w.Code, w.Body)
	}
	w := do(t, h, "POST", "/api/trace", sid, map[string]string{"url": "/x"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"body":"hi"`) {
		t.Fatalf("trace: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/api/history", sid, nil); !strings.Contains(w.Body.String(), `"/x"`) {
		t.Fatalf("history: %s", w.Body)
	}
	if w := do(t, h, "DELETE", "/api/session", sid, nil); w.Code != http.StatusNoContent {
		t.Fatalf("reset: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/config", sid, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("after reset: %d", w.Code)
	}
}

func TestSessionsAreIsolated(t *testing.T) {
	s, _ := newTestServer(t)
	h := s.Handler()
	a, b := newSID(t, h), newSID(t, h)
	do(t, h, "POST", "/api/config/example", a, map[string]any{})
	w := do(t, h, "GET", "/api/config", b, nil)
	if strings.Contains(w.Body.String(), "nginx.conf") {
		t.Fatalf("session b sees session a's files: %s", w.Body)
	}
}

func TestUploadZip(t *testing.T) {
	s, _ := newTestServer(t)
	h := s.Handler()
	sid := newSID(t, h)

	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	add := func(name, content string) {
		f, _ := zw.Create(name)
		_, _ = f.Write([]byte(content))
	}
	add("nginx/nginx.conf", "http { include /etc/nginx/conf.d/*.conf; }")
	add("nginx/conf.d/a.conf", "server { listen 80; location / { return 200 zipped; } }")
	add("nginx/../../evil.conf", "server {}")
	add("__MACOSX/._x", "junk")
	add("nginx/logo.png", "\x89PNG\x00\x00")
	_ = zw.Close()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("files", "conf.zip")
	_, _ = fw.Write(zbuf.Bytes())
	_ = mw.Close()
	req := httptest.NewRequest("POST", "/api/config/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set(SessionHeader, sid)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	var resp struct {
		State   configState `json:"state"`
		Skipped []string    `json:"skipped"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	var paths []string
	for _, f := range resp.State.Files {
		paths = append(paths, f.Path)
	}
	if strings.Join(paths, ",") != "evil.conf,nginx/conf.d/a.conf,nginx/nginx.conf" {
		t.Fatalf("files: %v", paths)
	}
	if len(resp.Skipped) != 1 || resp.Skipped[0] != "nginx/logo.png" {
		t.Fatalf("skipped: %v", resp.Skipped)
	}
	w = do(t, h, "POST", "/api/trace", sid, map[string]string{"url": "http://h/"})
	if !strings.Contains(w.Body.String(), `"body":"zipped"`) {
		t.Fatalf("trace: %s", w.Body)
	}
}

func TestErrorResponses(t *testing.T) {
	s, _ := newTestServer(t)
	h := s.Handler()
	w := do(t, h, "GET", "/no-such-page", "", nil)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("page 404: %d %s", w.Code, w.Header())
	}
	w = do(t, h, "GET", "/api/no-such", "", nil)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":"not_found"`) {
		t.Fatalf("api 404: %d %s", w.Code, w.Body)
	}
	w = do(t, h, "POST", "/", "", map[string]any{})
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") == "" || !strings.Contains(w.Body.String(), "nginx URI checker") {
		t.Fatalf("405: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/assets/nope.js", "", nil); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "<html") {
		t.Fatalf("asset 404: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/healthz", "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"ok"`) {
		t.Fatalf("healthz: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/i18n/ru.json", "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "trace.request") {
		t.Fatalf("catalog: %d", w.Code)
	}
	if w := do(t, h, "GET", "/", "", nil); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "{{VERSION}}") {
		t.Fatalf("index: %d", w.Code)
	}
}

func TestPanicIsHidden(t *testing.T) {
	s, _ := newTestServer(t)
	h := s.recoverer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("secret detail") }))
	for _, path := range []string{"/page", "/api/x"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "secret detail") {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}

func TestCrossOriginDenied(t *testing.T) {
	s, _ := newTestServer(t)
	req := httptest.NewRequest("POST", "/api/session", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "cross_origin") {
		t.Fatalf("cross-origin: %d %s", w.Code, w.Body)
	}
}

// A full store evicts the least recently used session instead of refusing
// new visitors; the evicted browser restores its workspace.
func TestSessionLimitEvictsOldest(t *testing.T) {
	s, store := newTestServer(t)
	h := s.Handler()
	first := newSID(t, h)
	second := newSID(t, h)
	for range 8 {
		newSID(t, h)
	}
	do(t, h, "GET", "/api/session", first, nil) // first is now recently used
	newSID(t, h)
	if store.Len() != 10 {
		t.Fatalf("sessions: %d", store.Len())
	}
	if w := do(t, h, "GET", "/api/session", first, nil); w.Code != http.StatusOK {
		t.Fatalf("recently used session evicted: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/session", second, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("oldest session kept: %d", w.Code)
	}
}

func TestMemoryLimitEvicts(t *testing.T) {
	s, store := newTestServer(t)
	store.SetMaxBytes(3000)
	h := s.Handler()
	big := strings.Repeat("# filler\n", 150) + "location / { return 200 ok; }" // ~1.4 KB
	a, b := newSID(t, h), newSID(t, h)
	for _, sid := range []string{a, b} {
		if w := do(t, h, "POST", "/api/config/text", sid, map[string]string{"text": big}); w.Code != http.StatusOK {
			t.Fatalf("paste: %d %s", w.Code, w.Body)
		}
	}
	c := newSID(t, h)
	do(t, h, "POST", "/api/config/text", c, map[string]string{"text": big})
	if w := do(t, h, "GET", "/api/session", a, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("oldest session should make room: %d", w.Code)
	}
	if _, bytes, evicted := store.Stats(); bytes > 3000 || evicted != 1 {
		t.Fatalf("bytes %d, evicted %d", bytes, evicted)
	}
}

// The browser reads the workspace after each change and puts it back into a
// new session when the server has lost the old one.
func TestWorkspaceRoundTrip(t *testing.T) {
	s, _ := newTestServer(t)
	h := s.Handler()
	sid := newSID(t, h)
	do(t, h, "POST", "/api/config/text", sid, map[string]any{"text": "location / { return 200 ws; }", "name": "conf/site.conf"})
	do(t, h, "PUT", "/api/fs", sid, map[string]any{"mode": "list", "paths": []string{"/srv/a.html", " "}})
	do(t, h, "POST", "/api/trace", sid, map[string]string{"url": "/x"})
	w := do(t, h, "GET", "/api/workspace", sid, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("get: %d %s", w.Code, w.Body)
	}
	var ws workspace
	if err := json.Unmarshal(w.Body.Bytes(), &ws); err != nil {
		t.Fatal(err)
	}
	if len(ws.Files) != 1 || ws.Files[0].Path != "conf/site.conf" || len(ws.History) != 1 || len(ws.FS.Paths) != 1 {
		t.Fatalf("workspace: %+v", ws)
	}

	fresh := newSID(t, h)
	if w := do(t, h, "PUT", "/api/workspace", fresh, ws); w.Code != http.StatusOK {
		t.Fatalf("put: %d %s", w.Code, w.Body)
	}
	w = do(t, h, "POST", "/api/trace", fresh, map[string]string{"url": "/y"})
	if !strings.Contains(w.Body.String(), `"body":"ws"`) || !strings.Contains(w.Body.String(), `"history_id":2`) {
		t.Fatalf("trace after restore: %s", w.Body)
	}
	if w := do(t, h, "GET", "/api/fs", fresh, nil); !strings.Contains(w.Body.String(), "/srv/a.html") {
		t.Fatalf("fs after restore: %s", w.Body)
	}

	bad := map[string]any{"files": []map[string]string{{"path": "../", "content": "x"}}}
	if w := do(t, h, "PUT", "/api/workspace", fresh, bad); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad path: %d %s", w.Code, w.Body)
	}
	many := map[string]any{"files": func() []map[string]string {
		var out []map[string]string
		for i := range 51 {
			out = append(out, map[string]string{"path": fmt.Sprintf("f%d.conf", i), "content": "#"})
		}
		return out
	}()}
	if w := do(t, h, "PUT", "/api/workspace", fresh, many); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too many files: %d %s", w.Code, w.Body)
	}
}

func TestRateLimit(t *testing.T) {
	store := session.NewStore(time.Hour, 100)
	acc, _ := logging.NewAccessLog(io.Discard, "text")
	s, err := New(Options{Static: web.Static(), Store: store, Access: acc, MaxUpload: 1 << 20, MaxFiles: 5, MaxBytes: 1 << 20, RateLimit: 1})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	limited := 0
	for range 15 {
		w := do(t, h, "GET", "/api/session", "x", nil)
		if w.Code == http.StatusTooManyRequests {
			limited++
			if w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), "rate_limited") {
				t.Fatalf("429 without Retry-After: %v %s", w.Header(), w.Body)
			}
		}
	}
	if limited != 5 { // burst is max(10, 3*rate)
		t.Fatalf("limited %d of 15", limited)
	}
	if w := do(t, h, "GET", "/api/health", "", nil); w.Code != http.StatusOK {
		t.Fatalf("health is limited: %d", w.Code)
	}
	if w := do(t, h, "GET", "/", "", nil); w.Code != http.StatusOK {
		t.Fatalf("page is limited: %d", w.Code)
	}
}

func TestClientIP(t *testing.T) {
	nets, err := ParseTrustedProxies("10.0.0.0/8, 192.168.1.5")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		trust  bool
		nets   bool
		peer   string
		xff    []string
		realIP string
		want   string
	}{
		{"no trust", false, false, "10.0.0.1:1", []string{"1.1.1.1"}, "", "10.0.0.1"},
		{"rightmost wins", true, false, "10.0.0.1:1", []string{"6.6.6.6, 2.2.2.2"}, "", "2.2.2.2"},
		{"skip trusted hops", true, true, "10.0.0.1:1", []string{"6.6.6.6, 3.3.3.3, 10.1.1.1"}, "", "3.3.3.3"},
		{"several headers", true, true, "10.0.0.1:1", []string{"6.6.6.6", "4.4.4.4, 192.168.1.5"}, "", "4.4.4.4"},
		{"untrusted peer", true, true, "8.8.8.8:1", []string{"1.1.1.1"}, "", "8.8.8.8"},
		{"garbage stops", true, false, "10.0.0.1:1", []string{"1.1.1.1, junk"}, "", "10.0.0.1"},
		{"real ip", true, false, "10.0.0.1:1", nil, "5.5.5.5", "5.5.5.5"},
	}
	for _, c := range cases {
		s := &Server{opt: Options{TrustProxy: c.trust}}
		if c.nets {
			s.opt.TrustedProxies = nets
		}
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.peer
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if c.realIP != "" {
			r.Header.Set("X-Real-IP", c.realIP)
		}
		if got := s.clientIP(r); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
	if _, err := ParseTrustedProxies("nope"); err == nil {
		t.Error("bad proxy list accepted")
	}
}

func TestIntroFlag(t *testing.T) {
	for _, on := range []bool{false, true} {
		store := session.NewStore(time.Hour, 10)
		acc, _ := logging.NewAccessLog(io.Discard, "text")
		s, err := New(Options{Static: web.Static(), Store: store, Access: acc, Intro: on})
		if err != nil {
			t.Fatal(err)
		}
		want := `data-intro="0"`
		if on {
			want = `data-intro="1"`
		}
		if w := do(t, s.Handler(), "GET", "/", "", nil); !strings.Contains(w.Body.String(), want) {
			t.Fatalf("intro %v: page has no %s", on, want)
		}
	}
}

// A dropped folder arrives as one multipart part per file. The folders in
// the file name must survive, with and without the separate "path" field.
func TestUploadFolderKeepsPaths(t *testing.T) {
	for _, withPathField := range []bool{false, true} {
		s, _ := newTestServer(t)
		h := s.Handler()
		sid := newSID(t, h)
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		for name, content := range map[string]string{
			"conf/nginx.conf":         "http { include /etc/nginx/vhosts.d/*.conf; }",
			"conf/vhosts.d/site.conf": "server { listen 80; location / { return 200 folder; } }",
		} {
			if withPathField {
				_ = mw.WriteField("path", name)
			}
			fw, _ := mw.CreateFormFile("files", name)
			_, _ = fw.Write([]byte(content))
		}
		_ = mw.Close()
		req := httptest.NewRequest("POST", "/api/config/upload", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set(SessionHeader, sid)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("upload: %d %s", w.Code, w.Body)
		}
		var resp struct {
			State configState `json:"state"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		var paths []string
		for _, f := range resp.State.Files {
			paths = append(paths, f.Path)
		}
		if strings.Join(paths, ",") != "conf/nginx.conf,conf/vhosts.d/site.conf" {
			t.Fatalf("path field %v: files %v", withPathField, paths)
		}
		w = do(t, h, "POST", "/api/trace", sid, map[string]string{"url": "http://h/"})
		if !strings.Contains(w.Body.String(), `"body":"folder"`) {
			t.Fatalf("path field %v: trace %s", withPathField, w.Body)
		}
	}
}
