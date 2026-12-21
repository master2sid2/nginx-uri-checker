package ngx

import (
	"errors"
	"path"
	"strconv"
	"strings"
)

// Request is the request to trace.
type Request struct {
	URL        string    `json:"url"`
	Method     string    `json:"method"`
	Headers    []Header  `json:"headers"`
	RemoteAddr string    `json:"remote_addr"`
	FS         FSOptions `json:"fs"`
}

// Header is a request or response header.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// FSOptions describes which files exist on the emulated server, for
// try_files, index, "if -f" and static files.
type FSOptions struct {
	// Mode is "list" (only Paths exist; the default), "all" (every file
	// exists) or "none" (nothing exists).
	Mode  string   `json:"mode"`
	Paths []string `json:"paths"`
}

type fsView struct {
	mode  string
	files []string
	dirs  map[string]bool
}

func newFSView(o FSOptions) *fsView {
	v := &fsView{mode: o.Mode, dirs: map[string]bool{}}
	if v.mode == "" {
		v.mode = "list"
	}
	for _, p := range o.Paths {
		p = strings.TrimSpace(p)
		if p == "" || strings.HasPrefix(p, "#") {
			continue
		}
		if strings.HasSuffix(p, "/") {
			v.addDir(strings.TrimSuffix(p, "/"))
			continue
		}
		v.files = append(v.files, p)
		if !hasGlob(p) {
			v.addDir(path.Dir(p))
		}
	}
	return v
}

// mount adds the uploaded files: they exist on disk in "list" mode.
func (v *fsView) mount(files []string) {
	if v.mode != "list" {
		return
	}
	for _, p := range files {
		v.files = append(v.files, p)
		v.addDir(path.Dir(p))
	}
}

func (v *fsView) addDir(d string) {
	for d != "" && d != "." && d != "/" {
		v.dirs[d] = true
		d = path.Dir(d)
	}
	v.dirs["/"] = true
}

func (v *fsView) isFile(p string) bool {
	if strings.HasSuffix(p, "/") {
		return false
	}
	p = path.Clean(p)
	switch v.mode {
	case "all":
		return true
	case "none":
		return false
	}
	for _, f := range v.files {
		if f == p {
			return true
		}
		if hasGlob(f) {
			if ok, _ := path.Match(f, p); ok {
				return true
			}
		}
	}
	return false
}

func (v *fsView) isDir(p string) bool {
	p = path.Clean(p)
	switch v.mode {
	case "all":
		return true
	case "none":
		return false
	}
	if v.dirs[p] {
		return true
	}
	for _, f := range v.files {
		if hasGlob(f) && strings.HasPrefix(f, p+"/") {
			return true
		}
	}
	return false
}

// parsedURL is the request line split the way nginx sees it.
type parsedURL struct {
	scheme     string
	host       string // as given, may include port
	hostname   string // lowercase, no port
	port       int
	portGiven  bool   // the URL names the port explicitly
	encoded    bool   // characters were percent-encoded as a browser does
	requestURI string // raw path and query
	path       string // raw path
	args       string
}

var errBadURL = errors.New("bad url")

func parseURL(raw string) (*parsedURL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errBadURL
	}
	// A browser drops tabs and newlines anywhere in a typed URL.
	s = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(s)
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	u := &parsedURL{scheme: "http"}
	if i := strings.Index(s, "://"); i > 0 {
		u.scheme = strings.ToLower(s[:i])
		s = s[i+3:]
	}
	if !strings.HasPrefix(s, "/") {
		i := strings.IndexAny(s, "/?")
		if i < 0 {
			u.host, s = s, "/"
		} else {
			u.host, s = s[:i], s[i:]
			if strings.HasPrefix(s, "?") {
				s = "/" + s
			}
		}
	}
	if u.scheme != "http" && u.scheme != "https" {
		return nil, errBadURL
	}
	u.port = 80
	if u.scheme == "https" {
		u.port = 443
	}
	u.hostname = u.host
	if u.host != "" {
		h, p := splitHostPort(u.host)
		if p != "" {
			n, err := strconv.Atoi(p)
			if err != nil || n <= 0 || n > 65535 {
				return nil, errBadURL
			}
			u.port, u.portGiven = n, true
		}
		u.hostname = h
	}
	u.hostname = strings.TrimSuffix(strings.ToLower(u.hostname), ".")
	if strings.ContainsAny(u.host, " \"<>") {
		return nil, errBadURL
	}
	s, u.encoded = browserEncode(s)
	u.requestURI = s
	u.path, u.args, _ = strings.Cut(s, "?")
	return u, nil
}

// browserEncode percent-encodes what a browser encodes before it sends a
// typed URL (the WHATWG path and query percent-encode sets): controls,
// space, non-ASCII bytes, '"', '<', '>'; in the path also '`', '{', '}';
// in the query also the single quote. "/report name/" goes out as
// "/report%20name/".
func browserEncode(s string) (string, bool) {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	changed := false
	inQuery := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '?' {
			inQuery = true
		}
		enc := c <= ' ' || c >= 0x7f || c == '"' || c == '<' || c == '>' ||
			(!inQuery && (c == '`' || c == '{' || c == '}')) ||
			(inQuery && c == '\'')
		if !enc {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
		changed = true
	}
	return b.String(), changed
}

func splitHostPort(h string) (string, string) {
	if strings.HasPrefix(h, "[") {
		if i := strings.Index(h, "]"); i > 0 {
			return h[:i+1], strings.TrimPrefix(h[i+1:], ":")
		}
		return h, ""
	}
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.Contains(h[:i], ":") {
		return h[:i], h[i+1:]
	}
	return h, ""
}

var errBadURI = errors.New("bad uri")

// normalizeURI decodes %XX escapes, resolves "." and ".." segments and,
// when merge is set, merges repeated slashes, like ngx_http_parse_complex_uri.
func normalizeURI(raw string, merge bool) (string, error) {
	dec, err := percentDecode(raw)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(dec, "/") {
		return "", errBadURI
	}
	parts := strings.Split(dec[1:], "/")
	out := make([]string, 0, len(parts))
	for i, p := range parts {
		last := i == len(parts)-1
		switch p {
		case ".":
			if last {
				out = append(out, "")
			}
			continue
		case "..":
			if len(out) == 0 {
				return "", errBadURI
			}
			out = out[:len(out)-1]
			if last {
				out = append(out, "")
			}
			continue
		case "":
			if merge && !last {
				continue
			}
		}
		out = append(out, p)
	}
	res := "/" + strings.Join(out, "/")
	if merge {
		for strings.Contains(res, "//") {
			res = strings.ReplaceAll(res, "//", "/")
		}
	}
	return res, nil
}

func percentDecode(s string) (string, error) {
	if !strings.Contains(s, "%") {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			b.WriteByte(s[i])
			continue
		}
		if i+2 >= len(s) || unhex(s[i+1]) < 0 || unhex(s[i+2]) < 0 {
			return "", errBadURI
		}
		c := byte(unhex(s[i+1])<<4 | unhex(s[i+2]))
		if c == 0 {
			return "", errBadURI
		}
		b.WriteByte(c)
		i += 2
	}
	return b.String(), nil
}

func unhex(c byte) int {
	switch {
	case '0' <= c && c <= '9':
		return int(c - '0')
	case 'a' <= c && c <= 'f':
		return int(c-'a') + 10
	case 'A' <= c && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// escapeURI escapes a decoded URI for an upstream request line, like
// ngx_escape_uri with NGX_ESCAPE_URI.
func escapeURI(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c >= 0x7f || c == '"' || c == '#' || c == '%' || c == '?' || c == '<' || c == '>' ||
			c == '\\' || c == '^' || c == '`' || c == '{' || c == '|' || c == '}' {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}
