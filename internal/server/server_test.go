package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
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

func TestSessionLimit(t *testing.T) {
	s, _ := newTestServer(t)
	h := s.Handler()
	for range 10 {
		newSID(t, h)
	}
	if w := do(t, h, "POST", "/api/session", "", map[string]any{}); w.Code != http.StatusTooManyRequests {
		t.Fatalf("limit: %d", w.Code)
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
