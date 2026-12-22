package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/master2sid2/nginx-uri-checker/internal/ngx"
	"github.com/master2sid2/nginx-uri-checker/internal/session"
)

// SessionHeader carries the session id. The UI keeps it in localStorage and
// the workspace itself in IndexedDB, so a browser keeps its workspace until
// it is reset and restores it when the server has forgotten the session.
const SessionHeader = "X-Session-ID"

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) decode(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		s.writeError(w, r, http.StatusUnsupportedMediaType, "json_required", "Content-Type must be application/json", nil)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		if maxBytesError(err) {
			s.writeError(w, r, http.StatusRequestEntityTooLarge, "too_large", "request body too large", nil)
			return false
		}
		s.writeError(w, r, http.StatusBadRequest, "bad_json", "invalid JSON body", nil)
		return false
	}
	return true
}

type sessionHandler func(http.ResponseWriter, *http.Request, *session.Session)

func (s *Server) withSession(h sessionHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(SessionHeader)
		sess, ok := s.opt.Store.Get(id)
		if id == "" || !ok {
			s.writeError(w, r, http.StatusUnauthorized, "session_expired", "session expired or unknown", nil)
			return
		}
		sess.Mu.Lock()
		defer sess.Mu.Unlock()
		h(w, r, sess)
	}
}

func (s *Server) newSession(w http.ResponseWriter, r *http.Request) {
	sess, err := s.opt.Store.New()
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "internal", "cannot create session", nil)
		return
	}
	s.log.Info("session created", "session", sess.ID[:8], "ip", s.clientIP(r))
	writeJSON(w, http.StatusCreated, map[string]any{"id": sess.ID, "ttl_seconds": int(s.opt.Store.TTL().Seconds())})
}

func (s *Server) getSession(w http.ResponseWriter, _ *http.Request, sess *session.Session) {
	writeJSON(w, http.StatusOK, map[string]any{
		"id": sess.ID, "created": sess.Created.UTC(), "files": sess.Files.Len(), "history": len(sess.History),
		"ttl_seconds": int(s.opt.Store.TTL().Seconds()),
	})
}

func (s *Server) deleteSession(w http.ResponseWriter, _ *http.Request, sess *session.Session) {
	s.opt.Store.Delete(sess.ID)
	s.log.Info("session reset", "session", sess.ID[:8])
	w.WriteHeader(http.StatusNoContent)
}

// ---- config ----

type fileInfo struct {
	Path string `json:"path"`
	Size int    `json:"size"`
	Used bool   `json:"used"`
}

type loadError struct {
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

type configState struct {
	Files   []fileInfo    `json:"files"`
	Entry   string        `json:"entry"`
	Auto    string        `json:"auto_entry"`
	Prefix  string        `json:"prefix"`
	Wrapped string        `json:"wrapped"`
	Notes   []ngx.Note    `json:"notes"`
	Error   *loadError    `json:"error"`
	Summary *ngx.Summary  `json:"summary"`
	FS      ngx.FSOptions `json:"fs"`
	Size    int           `json:"size"`
}

func (s *Server) state(sess *session.Session) configState {
	st := configState{Files: []fileInfo{}, Entry: sess.Entry, Notes: []ngx.Note{}, FS: sess.FS, Size: sess.Files.Size()}
	if st.FS.Paths == nil {
		st.FS.Paths = []string{}
	}
	used := map[string]bool{}
	if c := sess.Config; c != nil {
		for _, f := range c.Files {
			used[f] = true
		}
		st.Auto, st.Prefix, st.Wrapped, st.Notes = c.Entry, c.Prefix, c.Wrapped, c.Notes
		if st.Notes == nil {
			st.Notes = []ngx.Note{}
		}
		sum := c.Summary()
		st.Summary = &sum
	}
	for _, p := range sess.Files.Paths() {
		c, _ := sess.Files.Get(p)
		st.Files = append(st.Files, fileInfo{Path: p, Size: len(c), Used: used[p]})
	}
	if err := sess.LoadErr; err != nil {
		var pe *ngx.ParseError
		if errors.As(err, &pe) {
			st.Error = &loadError{File: pe.File, Line: pe.Line, Message: pe.Msg}
		} else {
			st.Error = &loadError{Message: err.Error()}
		}
	}
	return st
}

func (s *Server) getConfig(w http.ResponseWriter, _ *http.Request, sess *session.Session) {
	writeJSON(w, http.StatusOK, s.state(sess))
}

// setFiles replaces the session files and charges their size to the store.
func (s *Server) setFiles(sess *session.Session, fs *ngx.FileSet) {
	sess.Files = fs
	s.opt.Store.Fit(sess, int64(fs.Size()))
}

func (s *Server) clearConfig(w http.ResponseWriter, _ *http.Request, sess *session.Session) {
	s.setFiles(sess, ngx.NewFileSet())
	sess.Entry = ""
	sess.Reload()
	writeJSON(w, http.StatusOK, s.state(sess))
}

type textBody struct {
	Text  string `json:"text"`
	Name  string `json:"name"`
	Merge bool   `json:"merge"`
}

func (s *Server) pasteText(w http.ResponseWriter, r *http.Request, sess *session.Session) {
	var b textBody
	if !s.decode(w, r, &b, s.opt.MaxUpload) {
		return
	}
	if strings.TrimSpace(b.Text) == "" {
		s.writeError(w, r, http.StatusUnprocessableEntity, "empty_text", "text is empty", nil)
		return
	}
	fs := ngx.NewFileSet()
	if !b.Merge {
		sess.Entry = ""
	} else {
		fs = sess.Files.Clone()
	}
	if files, ok := ngx.SplitDump(b.Text); ok {
		for _, f := range files {
			fs.Add(f.Path, f.Content)
		}
		if !b.Merge {
			sess.Entry = ngx.CleanPath(files[0].Path)
		}
	} else {
		name := ngx.CleanPath(b.Name)
		if name == "" {
			name = "pasted.conf"
		}
		fs.Add(name, b.Text)
	}
	if !s.checkLimits(w, r, fs) {
		return
	}
	s.setFiles(sess, fs)
	sess.Reload()
	writeJSON(w, http.StatusOK, s.state(sess))
}

func (s *Server) checkLimits(w http.ResponseWriter, r *http.Request, fs *ngx.FileSet) bool {
	if s.opt.MaxFiles > 0 && fs.Len() > s.opt.MaxFiles {
		s.writeError(w, r, http.StatusRequestEntityTooLarge, "too_many_files", "too many files", map[string]int{"max": s.opt.MaxFiles})
		return false
	}
	if s.opt.MaxBytes > 0 && int64(fs.Size()) > s.opt.MaxBytes {
		s.writeError(w, r, http.StatusRequestEntityTooLarge, "config_too_large", "configuration too large", map[string]int64{"max": s.opt.MaxBytes})
		return false
	}
	return true
}

func (s *Server) loadExample(w http.ResponseWriter, _ *http.Request, sess *session.Session) {
	s.setFiles(sess, exampleFiles())
	sess.Entry = ""
	sess.FS = ngx.FSOptions{Mode: "list", Paths: exampleFSPaths()}
	sess.Reload()
	writeJSON(w, http.StatusOK, s.state(sess))
}

func (s *Server) getFile(w http.ResponseWriter, r *http.Request, sess *session.Session) {
	p := r.URL.Query().Get("path")
	c, ok := sess.Files.Get(p)
	if !ok {
		s.writeError(w, r, http.StatusNotFound, "file_not_found", "no such file", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"path": p, "content": c})
}

type fileBody struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func (s *Server) putFile(w http.ResponseWriter, r *http.Request, sess *session.Session) {
	var b fileBody
	if !s.decode(w, r, &b, s.opt.MaxUpload) {
		return
	}
	p := ngx.CleanPath(b.Path)
	if p == "" {
		s.writeError(w, r, http.StatusUnprocessableEntity, "bad_path", "invalid file path", nil)
		return
	}
	fs := sess.Files.Clone()
	fs.Add(p, b.Content)
	if !s.checkLimits(w, r, fs) {
		return
	}
	s.setFiles(sess, fs)
	sess.Reload()
	writeJSON(w, http.StatusOK, s.state(sess))
}

func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request, sess *session.Session) {
	p := r.URL.Query().Get("path")
	if _, ok := sess.Files.Get(p); !ok {
		s.writeError(w, r, http.StatusNotFound, "file_not_found", "no such file", nil)
		return
	}
	fs := ngx.NewFileSet()
	for _, q := range sess.Files.Paths() {
		if q != p {
			c, _ := sess.Files.Get(q)
			fs.Add(q, c)
		}
	}
	s.setFiles(sess, fs)
	if sess.Entry == p {
		sess.Entry = ""
	}
	sess.Reload()
	writeJSON(w, http.StatusOK, s.state(sess))
}

func (s *Server) setEntry(w http.ResponseWriter, r *http.Request, sess *session.Session) {
	var b struct {
		Entry string `json:"entry"`
	}
	if !s.decode(w, r, &b, 64<<10) {
		return
	}
	if b.Entry != "" {
		if _, ok := sess.Files.Get(b.Entry); !ok {
			s.writeError(w, r, http.StatusNotFound, "file_not_found", "no such file", nil)
			return
		}
	}
	sess.Entry = b.Entry
	sess.Reload()
	writeJSON(w, http.StatusOK, s.state(sess))
}

func (s *Server) getFS(w http.ResponseWriter, _ *http.Request, sess *session.Session) {
	writeJSON(w, http.StatusOK, s.state(sess).FS)
}

const maxFSPaths = 5000

func (s *Server) putFS(w http.ResponseWriter, r *http.Request, sess *session.Session) {
	var b ngx.FSOptions
	if !s.decode(w, r, &b, 2<<20) {
		return
	}
	if !s.cleanFS(w, r, &b) {
		return
	}
	sess.FS = b
	writeJSON(w, http.StatusOK, s.state(sess).FS)
}

// cleanFS validates disk options and drops empty paths.
func (s *Server) cleanFS(w http.ResponseWriter, r *http.Request, b *ngx.FSOptions) bool {
	switch b.Mode {
	case "", "list", "all", "none":
	default:
		s.writeError(w, r, http.StatusUnprocessableEntity, "bad_fs_mode", "mode must be list, all or none", nil)
		return false
	}
	if len(b.Paths) > maxFSPaths {
		s.writeError(w, r, http.StatusUnprocessableEntity, "too_many_paths", "too many paths", map[string]int{"max": maxFSPaths})
		return false
	}
	paths := make([]string, 0, len(b.Paths))
	for _, p := range b.Paths {
		if p = strings.TrimSpace(p); p != "" {
			paths = append(paths, p)
		}
	}
	b.Paths = paths
	return true
}

// ---- workspace ----

// workspace is the whole session as the browser stores it: it reads it after
// every change and sends it back when the server has lost the session.
type workspace struct {
	Files   []fileBody            `json:"files"`
	Entry   string                `json:"entry"`
	FS      ngx.FSOptions         `json:"fs"`
	History []session.HistoryItem `json:"history"`
}

func (s *Server) getWorkspace(w http.ResponseWriter, _ *http.Request, sess *session.Session) {
	ws := workspace{Files: []fileBody{}, Entry: sess.Entry, FS: sess.FS, History: sess.History}
	if ws.FS.Paths == nil {
		ws.FS.Paths = []string{}
	}
	if ws.History == nil {
		ws.History = []session.HistoryItem{}
	}
	for _, p := range sess.Files.Paths() {
		c, _ := sess.Files.Get(p)
		ws.Files = append(ws.Files, fileBody{Path: p, Content: c})
	}
	writeJSON(w, http.StatusOK, ws)
}

func (s *Server) putWorkspace(w http.ResponseWriter, r *http.Request, sess *session.Session) {
	var b workspace
	// JSON escaping can double the size of the files
	if !s.decode(w, r, &b, 2*max(s.opt.MaxBytes, s.opt.MaxUpload)+1<<20) {
		return
	}
	fs := ngx.NewFileSet()
	for _, f := range b.Files {
		p := ngx.CleanPath(f.Path)
		if p == "" {
			s.writeError(w, r, http.StatusUnprocessableEntity, "bad_path", "invalid file path", nil)
			return
		}
		fs.Add(p, f.Content)
	}
	if !s.checkLimits(w, r, fs) || !s.cleanFS(w, r, &b.FS) {
		return
	}
	entry := ngx.CleanPath(b.Entry)
	if _, ok := fs.Get(entry); !ok {
		entry = ""
	}
	for i := range b.History {
		b.History[i].Request.FS = ngx.FSOptions{}
	}
	s.setFiles(sess, fs)
	sess.Entry, sess.FS = entry, b.FS
	sess.SetHistory(b.History)
	sess.Reload()
	writeJSON(w, http.StatusOK, s.state(sess))
}

// ---- trace ----

type traceBody struct {
	URL        string       `json:"url"`
	Method     string       `json:"method"`
	Headers    []ngx.Header `json:"headers"`
	RemoteAddr string       `json:"remote_addr"`
	NoHistory  bool         `json:"no_history"`
}

func (b *traceBody) request(fs ngx.FSOptions) ngx.Request {
	return ngx.Request{URL: b.URL, Method: b.Method, Headers: b.Headers, RemoteAddr: b.RemoteAddr, FS: fs}
}

func (s *Server) trace(w http.ResponseWriter, r *http.Request, sess *session.Session) {
	var b traceBody
	if !s.decode(w, r, &b, 1<<20) {
		return
	}
	if strings.TrimSpace(b.URL) == "" {
		s.writeError(w, r, http.StatusUnprocessableEntity, "url_required", "url is required", nil)
		return
	}
	if sess.Config == nil {
		s.writeError(w, r, http.StatusConflict, "no_config", "load a configuration first", nil)
		return
	}
	req := b.request(sess.FS)
	res := ngx.Trace(sess.Config, req)
	s.log.Debug("trace", "session", sess.ID[:8], "kind", res.Kind, "status", res.Status, "steps", len(res.Steps))
	id := 0
	if !b.NoHistory {
		id = sess.AddHistory(historyItem(req, res))
	}
	writeJSON(w, http.StatusOK, map[string]any{"history_id": id, "result": res})
}

func historyItem(req ngx.Request, res *ngx.Result) session.HistoryItem {
	req.FS = ngx.FSOptions{}
	h := session.HistoryItem{Time: time.Now().UTC(), Request: req, Kind: res.Kind, Status: res.Status, Target: res.Target}
	if res.Location != nil {
		h.Location = res.Location.Label
	}
	return h
}

type batchBody struct {
	URLs       []string     `json:"urls"`
	Method     string       `json:"method"`
	Headers    []ngx.Header `json:"headers"`
	RemoteAddr string       `json:"remote_addr"`
}

type batchItem struct {
	URL      string   `json:"url"`
	Kind     string   `json:"kind"`
	Status   int      `json:"status"`
	Location *ngx.Ref `json:"location,omitempty"`
	Server   *ngx.Ref `json:"server,omitempty"`
	URI      string   `json:"uri"`
	Target   string   `json:"target,omitempty"`
	Notes    int      `json:"notes"`
}

const maxBatch = 500

func (s *Server) traceBatch(w http.ResponseWriter, r *http.Request, sess *session.Session) {
	var b batchBody
	if !s.decode(w, r, &b, 2<<20) {
		return
	}
	if sess.Config == nil {
		s.writeError(w, r, http.StatusConflict, "no_config", "load a configuration first", nil)
		return
	}
	urls := slices.DeleteFunc(b.URLs, func(u string) bool { return strings.TrimSpace(u) == "" })
	if len(urls) == 0 || len(urls) > maxBatch {
		s.writeError(w, r, http.StatusUnprocessableEntity, "batch_size", "between 1 and 500 urls", map[string]int{"max": maxBatch})
		return
	}
	out := make([]batchItem, 0, len(urls))
	for _, u := range urls {
		tb := traceBody{URL: strings.TrimSpace(u), Method: b.Method, Headers: b.Headers, RemoteAddr: b.RemoteAddr}
		res := ngx.Trace(sess.Config, tb.request(sess.FS))
		out = append(out, batchItem{URL: tb.URL, Kind: res.Kind, Status: res.Status, Location: res.Location,
			Server: res.Server, URI: res.URI, Target: res.Target, Notes: len(res.Notes)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) getHistory(w http.ResponseWriter, _ *http.Request, sess *session.Session) {
	h := sess.History
	if h == nil {
		h = []session.HistoryItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": h})
}

func (s *Server) clearHistory(w http.ResponseWriter, _ *http.Request, sess *session.Session) {
	sess.History = nil
	w.WriteHeader(http.StatusNoContent)
}

// drain discards the rest of a body so the connection can be reused.
func drain(r io.Reader) { _, _ = io.Copy(io.Discard, io.LimitReader(r, 1<<20)) }
