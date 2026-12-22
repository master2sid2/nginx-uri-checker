package server

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/master2sid2/nginx-uri-checker/internal/ngx"
	"github.com/master2sid2/nginx-uri-checker/internal/session"
)

// maxFileSize is the largest single config file accepted.
const maxFileSize = 4 << 20

var errLimit = errors.New("limit exceeded")

// collector gathers uploaded files and enforces the limits.
type collector struct {
	fs       *ngx.FileSet
	maxFiles int
	maxBytes int64
	total    int64
	skipped  []string
}

func (c *collector) add(name string, data []byte) error {
	p := ngx.CleanPath(strings.TrimLeft(strings.ReplaceAll(name, "\\", "/"), "/"))
	base := path.Base(p)
	switch {
	case p == "", strings.HasPrefix(p, "__MACOSX/"), strings.Contains(p, "/__MACOSX/"),
		base == ".DS_Store", strings.HasPrefix(base, "._"), strings.Contains(p, "/.git/"), strings.HasPrefix(p, ".git/"):
		return nil
	}
	if len(data) > maxFileSize || bytes.IndexByte(data[:min(len(data), 8192)], 0) >= 0 || !utf8.Valid(data) {
		c.skipped = append(c.skipped, p)
		return nil
	}
	c.total += int64(len(data))
	if c.maxBytes > 0 && c.total > c.maxBytes {
		return errLimit
	}
	c.fs.Add(p, string(data))
	if c.maxFiles > 0 && c.fs.Len() > c.maxFiles {
		return errLimit
	}
	return nil
}

func readLimited(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxFileSize+1))
	return b, err
}

func (c *collector) addArchive(name string, data []byte) error {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".zip"):
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return err
		}
		for _, f := range zr.File {
			if f.FileInfo().IsDir() || !f.Mode().IsRegular() {
				continue
			}
			if f.UncompressedSize64 > maxFileSize {
				c.skipped = append(c.skipped, f.Name)
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			b, err := readLimited(rc)
			_ = rc.Close()
			if err != nil {
				return err
			}
			if err := c.add(f.Name, b); err != nil {
				return err
			}
		}
		return nil
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return err
		}
		defer func() { _ = gz.Close() }()
		return c.addTar(gz)
	case strings.HasSuffix(lower, ".tar"):
		return c.addTar(bytes.NewReader(data))
	}
	return c.add(name, data)
}

func (c *collector) addTar(r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if h.Size > maxFileSize {
			c.skipped = append(c.skipped, h.Name)
			continue
		}
		b, err := readLimited(tr)
		if err != nil {
			return err
		}
		if err := c.add(h.Name, b); err != nil {
			return err
		}
	}
}

func isArchive(name string) bool {
	l := strings.ToLower(name)
	return strings.HasSuffix(l, ".zip") || strings.HasSuffix(l, ".tar.gz") || strings.HasSuffix(l, ".tgz") || strings.HasSuffix(l, ".tar")
}

// upload accepts multipart files: plain config files (the file name may
// carry a relative path, as a folder upload sends) and zip/tar archives.
// With ?merge=1 the files are added to the current set.
func (s *Server) upload(w http.ResponseWriter, r *http.Request, sess *session.Session) {
	r.Body = http.MaxBytesReader(w, r.Body, s.opt.MaxUpload)
	mr, err := r.MultipartReader()
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "multipart_required", "multipart/form-data body expected", nil)
		return
	}
	merge := r.URL.Query().Get("merge") == "1"
	c := &collector{fs: ngx.NewFileSet(), maxFiles: s.opt.MaxFiles, maxBytes: s.opt.MaxBytes}
	if merge {
		c.fs = sess.Files.Clone()
		c.total = int64(c.fs.Size())
	}
	got := 0
	nextPath := "" // the "path" field sent right before a file part
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			s.uploadError(w, r, err)
			return
		}
		if part.FormName() == "path" {
			b, err := io.ReadAll(io.LimitReader(part, 4096))
			if err != nil {
				s.uploadError(w, r, err)
				return
			}
			nextPath = string(b)
			continue
		}
		name := rawFileName(part)
		if nextPath != "" {
			name, nextPath = nextPath, ""
		}
		if part.FormName() != "files" || name == "" {
			drain(part)
			continue
		}
		var data []byte
		if isArchive(name) {
			data, err = io.ReadAll(part)
		} else {
			data, err = readLimited(part)
		}
		if err != nil {
			s.uploadError(w, r, err)
			return
		}
		got++
		if err := c.addArchive(name, data); err != nil {
			s.uploadError(w, r, err)
			return
		}
	}
	if got == 0 {
		s.writeError(w, r, http.StatusUnprocessableEntity, "no_files", "no files in the upload", nil)
		return
	}
	if c.fs.Len() == 0 {
		s.writeError(w, r, http.StatusUnprocessableEntity, "no_text_files", "no text files found in the upload", map[string]any{"skipped": c.skipped})
		return
	}
	s.setFiles(sess, c.fs)
	if !merge {
		sess.Entry = ""
	}
	sess.Reload()
	st := s.state(sess)
	writeJSON(w, http.StatusOK, map[string]any{"state": st, "skipped": c.skipped})
}

// rawFileName returns the file name of a multipart part with its folders.
// multipart.Part.FileName keeps only the base name, which would flatten an
// uploaded config directory ("conf.d/site.conf" -> "site.conf").
func rawFileName(p *multipart.Part) string {
	_, params, err := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
	if err != nil {
		return p.FileName()
	}
	return strings.ReplaceAll(params["filename"], "\\", "/")
}

func (s *Server) uploadError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case maxBytesError(err):
		s.writeError(w, r, http.StatusRequestEntityTooLarge, "too_large", "upload too large", map[string]int64{"max": s.opt.MaxUpload})
	case errors.Is(err, errLimit):
		s.writeError(w, r, http.StatusRequestEntityTooLarge, "config_too_large", "too many files or bytes", map[string]any{"max_files": s.opt.MaxFiles, "max": s.opt.MaxBytes})
	default:
		s.writeError(w, r, http.StatusBadRequest, "bad_archive", "cannot read the upload", nil)
	}
}
