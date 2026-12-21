package ngx

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// expand substitutes $var, ${var} and $1..$9 in s. Like nginx's script
// engine it runs twice: a "lengths" pass evaluates every variable first,
// then the "values" pass builds the string. A map with a regex evaluated in
// the first pass therefore overwrites $1..$9 for the whole string.
func (r *run) expand(s string) string {
	if !strings.Contains(s, "$") {
		return s
	}
	r.expandPass(s)
	return r.expandPass(s)
}

func (r *run) expandPass(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '$' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		n := s[i+1]
		switch {
		case n >= '0' && n <= '9':
			idx := int(n - '0')
			if idx < len(r.caps) {
				b.WriteString(r.caps[idx])
			}
			i++
		case n == '{':
			end := strings.IndexByte(s[i+2:], '}')
			if end < 0 {
				b.WriteByte(c)
				continue
			}
			b.WriteString(r.getVar(s[i+2 : i+2+end]))
			i += 2 + end
		case isVarChar(n):
			j := i + 1
			for j < len(s) && isVarChar(s[j]) {
				j++
			}
			b.WriteString(r.getVar(s[i+1 : j]))
			i = j - 1
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isVarChar(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// getVar returns the value of a variable as nginx would compute it now.
func (r *run) getVar(name string) string {
	if v, ok := r.vars[name]; ok {
		return v
	}
	if _, ok := r.cfg.Maps[name]; ok {
		return r.evalMap(name)
	}
	if _, ok := r.cfg.Geos[name]; ok {
		return r.evalGeo(name)
	}
	if v, ok := r.builtin(name); ok {
		return v
	}
	if !r.unknownVars[name] {
		r.unknownVars[name] = true
		r.warn(note("var_unknown", nil, "name", "$"+name))
	}
	return ""
}

func (r *run) builtin(name string) (string, bool) {
	switch name {
	case "uri", "document_uri":
		return r.uri, true
	case "request_uri":
		return r.u.requestURI, true
	case "args", "query_string":
		return r.args, true
	case "is_args":
		if r.args != "" {
			return "?", true
		}
		return "", true
	case "host":
		if r.u.hostname != "" {
			return r.u.hostname, true
		}
		return r.serverName(), true
	case "scheme":
		return r.u.scheme, true
	case "https":
		if r.u.scheme == "https" {
			return "on", true
		}
		return "", true
	case "request_method":
		return r.method, true
	case "remote_addr", "binary_remote_addr":
		return r.remoteAddr, true
	case "realip_remote_addr":
		if r.realipAddr != "" {
			return r.realipAddr, true
		}
		return r.remoteAddr, true
	case "remote_port", "realip_remote_port":
		return "51234", true
	case "server_name":
		return r.serverName(), true
	case "server_port":
		return strconv.Itoa(r.u.port), true
	case "server_addr":
		return "127.0.0.1", true
	case "server_protocol":
		return "HTTP/1.1", true
	case "request":
		return r.method + " " + r.u.requestURI + " HTTP/1.1", true
	case "document_root", "realpath_root":
		root, _ := r.docRoot()
		return root, true
	case "request_filename":
		p, _ := r.mapURIToPath(r.uri)
		return p, true
	case "content_type":
		return r.headers["content-type"], true
	case "content_length":
		return r.headers["content-length"], true
	case "status":
		// ngx_http_variable_status
		s := r.errStatus
		if s == 0 {
			s = r.respStatus
		}
		return fmt.Sprintf("%03d", s), true
	case "hostname":
		return "nginx-host", true
	case "nginx_version":
		return "1.31.7", true
	case "pid":
		return "1", true
	case "connection", "connection_requests", "request_length", "bytes_sent", "body_bytes_sent",
		"request_body", "request_time", "limit_rate", "upstream_addr", "upstream_status", "msec", "pipe":
		return "", true
	case "time_local":
		return time.Now().Format("02/Jan/2006:15:04:05 -0700"), true
	case "time_iso8601":
		return time.Now().Format(time.RFC3339), true
	case "request_id":
		if r.requestID == "" {
			b := make([]byte, 16)
			_, _ = rand.Read(b)
			r.requestID = hex.EncodeToString(b)
		}
		return r.requestID, true
	case "proxy_add_x_forwarded_for":
		if x := r.headers["x-forwarded-for"]; x != "" {
			return x + ", " + r.remoteAddr, true
		}
		return r.remoteAddr, true
	case "proxy_host":
		return r.proxyHost, true
	case "fastcgi_script_name":
		return r.fcgiScript(), true
	case "fastcgi_path_info":
		return r.fcgiPathInfo, true
	}
	switch {
	case strings.HasPrefix(name, "http_"):
		h := strings.ReplaceAll(strings.TrimPrefix(name, "http_"), "_", "-")
		if h == "host" && r.headers["host"] == "" {
			return r.u.host, true
		}
		return r.headers[h], true
	case strings.HasPrefix(name, "arg_"):
		return argValue(r.args, strings.TrimPrefix(name, "arg_")), true
	case strings.HasPrefix(name, "cookie_"):
		return cookieValue(r.headers["cookie"], strings.TrimPrefix(name, "cookie_")), true
	case strings.HasPrefix(name, "sent_http_"), strings.HasPrefix(name, "upstream_http_"),
		strings.HasPrefix(name, "sent_trailer_"), strings.HasPrefix(name, "upstream_"):
		return "", true
	}
	return "", false
}

// argValue returns the raw (not decoded) value of a query argument; the
// name compares case-insensitively, like nginx.
func argValue(args, name string) string {
	for _, kv := range strings.Split(args, "&") {
		k, v, _ := strings.Cut(kv, "=")
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func cookieValue(header, name string) string {
	for _, part := range strings.Split(header, ";") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func (r *run) serverName() string {
	if r.server != nil {
		for _, n := range r.server.Names {
			return n
		}
	}
	return ""
}

// evalMap computes a map variable, recording how the value was chosen.
func (r *run) evalMap(name string) string {
	m := r.cfg.Maps[name]
	if v, ok := r.mapCache[name]; ok && !m.Volatile {
		return v
	}
	if r.mapBusy[name] {
		r.warn(note("map_cycle", m.D.Src(), "var", "$"+name))
		return ""
	}
	r.mapBusy[name] = true
	defer delete(r.mapBusy, name)

	r.depth++
	input := r.expand(m.Source)
	r.depth--
	val, ent, reason := "", (*mapEntry)(nil), "none"
	key := input
	if m.Hostnames {
		key = strings.TrimSuffix(strings.ToLower(key), ".")
	}
	if e, ok := m.Exact[key]; ok {
		ent, reason = e, "exact"
	}
	if ent == nil && m.Hostnames {
		best := 0
		for _, e := range m.Wild {
			if n := wildMatch(e.key, key); n > best {
				best, ent, reason = n, e, "wildcard"
			}
		}
	}
	var caps []string
	if ent == nil {
		for _, e := range m.Regex {
			mt, err := e.re.Exec(input)
			if err != nil {
				r.warn(note("regex_timeout", e.src, "regex", e.re.Src))
				continue
			}
			if mt != nil {
				ent, reason, caps = e, "regex", mt.Groups
				r.setCaps(mt) // nginx overwrites $1..$9 here as well
				break
			}
		}
	}
	if ent == nil && m.Default != nil {
		ent, reason = m.Default, "default"
	}
	if ent != nil {
		r.depth++
		val = r.expand(ent.value)
		r.depth--
	}
	params := []string{"var", "$" + name, "source", m.Source, "input", input, "value", val, "reason", reason}
	src := m.D.Src()
	if ent != nil {
		params = append(params, "key", ent.key)
		src = ent.src
	}
	if len(caps) > 1 {
		params = append(params, "captures", strings.Join(caps[1:], ", "))
	}
	r.step("map", "map_eval", lvlInfo, src, params...)
	r.mapCache[name] = val
	return val
}

// wildMatch returns the length of the matched part when host matches a
// wildcard server or map name ("*.example.com", ".example.com",
// "www.example.*"), or 0.
func wildMatch(pattern, host string) int {
	switch {
	case strings.HasPrefix(pattern, "*."):
		suf := pattern[1:]
		if strings.HasSuffix(host, suf) && len(host) > len(suf) {
			return len(suf)
		}
	case strings.HasPrefix(pattern, "."):
		if host == pattern[1:] || strings.HasSuffix(host, pattern) {
			return len(pattern)
		}
	case strings.HasSuffix(pattern, ".*"):
		pre := pattern[:len(pattern)-1]
		if strings.HasPrefix(host, pre) && len(host) > len(pre) {
			return len(pre)
		}
	}
	return 0
}

// setCaps makes a match's captures current. Every successful match
// replaces them, even one without groups: real nginx answers "id-" for
// "location ~ ^/p/(\d+)$ { rewrite ^ /x?id=$1; }" (see the parity tests).
func (r *run) setCaps(m *Match) {
	r.caps = m.Groups
	for k, v := range m.Named {
		r.vars[k] = v
	}
}

// splitArgs splits "uri?args" (after variable expansion).
func splitArgs(s string) (string, string, bool) {
	u, a, ok := strings.Cut(s, "?")
	return u, a, ok
}

func isRedirectURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "$scheme")
}

// absoluteURL turns a relative redirect target into the absolute URL nginx
// sends with absolute_redirect on.
func (r *run) absoluteURL(target string) string {
	if strings.Contains(target, "://") {
		return target
	}
	if v, _ := r.eff("absolute_redirect"); v != nil && len(v.Args) > 0 && v.Args[0] == "off" {
		return target
	}
	host := r.u.hostname
	if v, _ := r.eff("server_name_in_redirect"); v != nil && len(v.Args) > 0 && v.Args[0] == "on" || host == "" {
		host = r.serverName()
	}
	port := ""
	def := 80
	if r.u.scheme == "https" {
		def = 443
	}
	if v, _ := r.eff("port_in_redirect"); (v == nil || len(v.Args) == 0 || v.Args[0] != "off") && r.u.port != def {
		port = ":" + strconv.Itoa(r.u.port)
	}
	return r.u.scheme + "://" + host + port + target
}
