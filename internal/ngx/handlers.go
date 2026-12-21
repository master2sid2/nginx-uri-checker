package ngx

import (
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// access applies limit_except, allow/deny and auth_basic.
func (r *run) access() *Result {
	if r.loc != nil {
		for _, d := range r.loc.D.Block {
			if d.Name != "limit_except" || !d.HasBlock {
				continue
			}
			allowed := false
			for _, m := range d.Args {
				m = strings.ToUpper(m)
				if m == r.method || (m == "GET" && r.method == "HEAD") {
					allowed = true
				}
			}
			if allowed {
				r.step("access", "limit_except_pass", lvlSkip, d.Src(), "methods", strings.Join(d.Args, " "), "method", r.method)
				continue
			}
			r.step("access", "limit_except_apply", lvlInfo, d.Src(), "methods", strings.Join(d.Args, " "), "method", r.method)
			if res := r.checkRules(rulesIn(d.Block)); res != nil {
				return res
			}
		}
	}
	if res := r.checkRules(r.effAll("allow", "deny")); res != nil {
		return res
	}
	if d, _ := r.eff("auth_basic"); d != nil && len(d.Args) > 0 && d.Args[0] != "off" {
		if r.headers["authorization"] != "" {
			r.step("access", "auth_basic_assumed", lvlInfo, d.Src(), "realm", d.Args[0])
		} else {
			r.step("access", "auth_basic_required", lvlError, d.Src(), "realm", d.Args[0])
			return r.finish(401, d.Src())
		}
	}
	if d, _ := r.eff("auth_request"); d != nil && len(d.Args) > 0 && d.Args[0] != "off" {
		r.step("access", "auth_request", lvlWarn, d.Src(), "uri", d.Args[0])
	}
	return nil
}

func rulesIn(ds []*Directive) []*Directive {
	var out []*Directive
	for _, d := range ds {
		if d.Name == "allow" || d.Name == "deny" {
			out = append(out, d)
		}
	}
	return out
}

func (r *run) checkRules(rules []*Directive) *Result {
	if len(rules) == 0 {
		return nil
	}
	addr, err := netip.ParseAddr(r.remoteAddr)
	for _, d := range rules {
		if len(d.Args) != 1 {
			continue
		}
		v := d.Args[0]
		match := false
		switch {
		case v == "all":
			match = true
		case strings.HasPrefix(v, "unix:"):
			match = false
		case err == nil && strings.Contains(v, "/"):
			if p, perr := netip.ParsePrefix(v); perr == nil {
				match = p.Contains(addr.Unmap())
			}
		case err == nil:
			if a, aerr := netip.ParseAddr(v); aerr == nil {
				match = a.Unmap() == addr.Unmap()
			}
		}
		if !match {
			continue
		}
		if d.Name == "deny" {
			r.step("access", "access_deny", lvlError, d.Src(), "rule", v, "addr", r.remoteAddr)
			return r.finish(403, d.Src())
		}
		r.step("access", "access_allow", lvlMatch, d.Src(), "rule", v, "addr", r.remoteAddr)
		return nil
	}
	r.step("access", "access_default", lvlInfo, nil, "addr", r.remoteAddr)
	return nil
}

// tryFiles runs try_files of the current location. done reports that the
// request finished (or was redirected) there.
func (r *run) tryFiles() (*Result, bool) {
	if r.loc == nil {
		return nil, false
	}
	d := local(r.loc.D.Block, "try_files")
	if d == nil || len(d.Args) < 2 {
		return nil, false
	}
	r.step("try_files", "try_files", lvlInfo, d.Src(), "args", strings.Join(d.Args, " "))
	r.depth++
	defer func() { r.depth-- }()
	for _, a := range d.Args[:len(d.Args)-1] {
		// Like ngx_http_core_try_files: a trailing "/" marks a directory
		// test and is cut from the template, so "$uri/" tests "$uri".
		isDir := strings.HasSuffix(a, "/")
		v := r.expand(strings.TrimSuffix(a, "/"))
		p, _ := r.mapURIToPath(v)
		exists := false
		if isDir {
			exists = r.fs.isDir(p)
		} else {
			exists = r.fs.isFile(p)
		}
		kind := "file"
		if isDir {
			kind = "dir"
		}
		if !exists {
			r.step("try_files", "try_files_miss", lvlSkip, d.Src(), "value", a, "uri", v, "path", p, "kind", kind)
			continue
		}
		r.step("try_files", "try_files_hit", lvlMatch, d.Src(), "value", a, "uri", v, "path", p, "kind", kind)
		r.uri = v
		return nil, false
	}
	last := d.Args[len(d.Args)-1]
	switch {
	case strings.HasPrefix(last, "="):
		code, err := strconv.Atoi(last[1:])
		if err != nil {
			r.warn(note("directive_bad", d.Src(), "directive", d.Name))
			code = 500
		}
		r.step("try_files", "try_files_code", lvlFinal, d.Src(), "code", strconv.Itoa(code))
		return r.finish(code, d.Src()), true
	case strings.HasPrefix(last, "@"):
		r.step("try_files", "try_files_named", lvlInfo, d.Src(), "name", last)
		return r.gotoNamed(last[1:], d.Src()), true
	}
	// ngx_http_split_args: without "?" the arguments are dropped, which is
	// why configs write "/index.php?$args".
	u, a, _ := splitArgs(r.expand(last))
	r.step("try_files", "try_files_fallback", lvlInfo, d.Src(), "value", last, "uri", u, "args", a)
	return r.internalRedirect(u, a, d.Src()), true
}

var passHandlers = []string{"proxy_pass", "fastcgi_pass", "uwsgi_pass", "scgi_pass", "grpc_pass", "memcached_pass"}

var moduleHandlers = []string{"content_by_lua_block", "content_by_lua_file", "content_by_lua", "js_content", "perl",
	"stub_status", "empty_gif", "mp4", "flv", "dav_methods", "image_filter", "xslt_stylesheet"}

// content picks the content handler of the final location.
func (r *run) content() *Result {
	var handler *Directive
	inherited := false
	if r.ifCtx != nil {
		for _, d := range r.ifCtx.Block {
			if slices.Contains(passHandlers, d.Name) || slices.Contains(moduleHandlers, d.Name) {
				handler = d
			}
		}
		r.warn(note("if_in_location", r.ifCtx.Src()))
	}
	if handler == nil && r.loc != nil {
		for _, d := range r.loc.D.Block {
			if slices.Contains(passHandlers, d.Name) || slices.Contains(moduleHandlers, d.Name) {
				handler = d
			}
		}
		inherited = handler != nil && r.ifCtx != nil
	}
	if handler == nil {
		return r.static()
	}
	switch handler.Name {
	case "proxy_pass", "grpc_pass", "uwsgi_pass", "scgi_pass", "memcached_pass":
		return r.proxy(handler, inherited)
	case "fastcgi_pass":
		return r.fastcgi(handler)
	}
	r.step("content", "content_module", lvlFinal, handler.Src(), "directive", handler.Name)
	res := r.result("module", 0)
	res.Handler, res.HandlerSrc = handler.String(), handler.Src()
	return res
}

func (r *run) static() *Result {
	if strings.HasSuffix(r.uri, "/") {
		index := []string{"index.html"}
		var src *Src
		if d, _ := r.eff("index"); d != nil && len(d.Args) > 0 {
			index, src = d.Args, d.Src()
		}
		r.step("content", "index", lvlInfo, src, "files", strings.Join(index, " "))
		r.depth++
		for _, idx := range index {
			v := r.expand(idx)
			if strings.HasPrefix(v, "/") {
				r.depth--
				r.step("content", "index_absolute", lvlInfo, src, "uri", v)
				return r.internalRedirect(v, r.args, src)
			}
			u := r.uri + v
			p, _ := r.mapURIToPath(u)
			if r.fs.isFile(p) {
				r.step("content", "index_hit", lvlMatch, src, "file", v, "path", p)
				r.depth--
				return r.internalRedirect(u, r.args, src)
			}
			r.step("content", "index_miss", lvlSkip, src, "file", v, "path", p)
		}
		r.depth--
		if d, _ := r.eff("autoindex"); d != nil && len(d.Args) > 0 && d.Args[0] == "on" {
			p, _ := r.mapURIToPath(r.uri)
			r.step("content", "autoindex", lvlFinal, d.Src(), "path", p)
			res := r.result("autoindex", 200)
			res.Target = p
			return res
		}
		p, _ := r.mapURIToPath(r.uri)
		if r.fs.isDir(p) {
			r.step("content", "dir_forbidden", lvlError, nil, "path", p)
			return r.finish(403, nil)
		}
		r.step("content", "dir_missing", lvlError, nil, "path", p)
		return r.finish(404, nil)
	}
	p, via := r.mapURIToPath(r.uri)
	switch {
	case r.fs.isFile(p):
		r.step("content", "static_file", lvlFinal, via, "path", p)
		res := r.result("static", 200)
		res.Target = p
		return res
	case r.fs.isDir(p):
		target := r.uri + "/"
		if r.args != "" {
			target += "?" + r.args
		}
		r.step("content", "static_dir_redirect", lvlFinal, via, "path", p, "target", target)
		return r.redirect(301, r.absoluteURL(target))
	}
	r.step("content", "static_missing", lvlError, via, "path", p)
	return r.finish(404, nil)
}

// rootLevel finds the root or alias that applies and the location that
// defines it (nil for server/http level).
func (r *run) rootLevel() (*Directive, *Location) {
	if r.ifCtx != nil {
		for _, d := range r.ifCtx.Block {
			if d.Name == "root" || d.Name == "alias" {
				return d, r.loc
			}
		}
	}
	for l := r.loc; l != nil; l = l.Parent {
		for _, d := range l.D.Block {
			if d.Name == "root" || d.Name == "alias" {
				return d, l
			}
		}
	}
	if d, lvl := r.eff("root"); d != nil && lvl >= 0 {
		return d, nil
	}
	return nil, nil
}

// mapURIToPath maps a URI to a file path like ngx_http_map_uri_to_path.
func (r *run) mapURIToPath(uri string) (string, *Src) {
	d, loc := r.rootLevel()
	if d == nil || len(d.Args) == 0 {
		return NginxPrefix + "html" + uri, nil
	}
	r.depth++
	v := prefixed(r.expand(d.Args[0]))
	r.depth--
	if d.Name == "root" {
		return v + uri, d.Src()
	}
	if loc != nil && (loc.Mod == "~" || loc.Mod == "~*") {
		return v, d.Src()
	}
	rest := uri
	if loc != nil && strings.HasPrefix(uri, loc.Name) {
		rest = uri[len(loc.Name):]
	}
	return v + rest, d.Src()
}

func (r *run) docRoot() (string, *Src) {
	d, _ := r.rootLevel()
	if d == nil || len(d.Args) == 0 {
		return NginxPrefix + "html", nil
	}
	return prefixed(r.expand(d.Args[0])), d.Src()
}

func (r *run) proxy(d *Directive, inherited bool) *Result {
	if len(d.Args) == 0 {
		r.warn(note("directive_bad", d.Src(), "directive", d.Name))
		return r.finish(500, d.Src())
	}
	raw := d.Args[0]
	hasVars := strings.Contains(raw, "$")
	url := r.expand(raw)
	scheme, rest, ok := strings.Cut(url, "://")
	if !ok {
		scheme, rest = "", url
	}
	host, uriPart := rest, ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		host, uriPart = rest[:i], rest[i:]
	}
	r.proxyHost = host
	kind := strings.TrimSuffix(d.Name, "_pass")
	regexLoc := r.loc != nil && (r.loc.Mod == "~" || r.loc.Mod == "~*" || r.loc.Mod == "@")
	inIf := r.ifCtx != nil && !inherited
	if !hasVars && uriPart != "" && (regexLoc || inIf) {
		r.warn(note("proxy_uri_forbidden", d.Src()))
	}
	var upURI, how string
	switch {
	case hasVars && uriPart != "":
		upURI, how = uriPart, "vars"
	case uriPart == "" && r.validUnparsed:
		upURI, how = r.u.requestURI, "unparsed"
	default:
		locLen := 0
		valid := r.validLocation && !inherited
		if valid && uriPart != "" && r.loc != nil && (r.loc.Mod == "" || r.loc.Mod == "=" || r.loc.Mod == "^~") {
			locLen = len(r.loc.Name)
		}
		prefix := ""
		if valid {
			prefix = uriPart
		}
		tail := ""
		if locLen <= len(r.uri) {
			tail = r.uri[locLen:]
		}
		if r.internal || r.quotedURI {
			tail = escapeURI(tail)
		}
		upURI = prefix + tail
		if r.args != "" {
			upURI += "?" + r.args
		}
		switch {
		case locLen > 0:
			how = "replace_prefix"
		case uriPart != "" && !valid:
			how = "uri_part_ignored"
		case uriPart != "":
			how = "prepend"
		default:
			how = "changed_uri"
		}
	}
	// $uri and captures are decoded; built into proxy_pass through
	// variables they go out raw, and a space breaks the request line
	// (checked with nginx 1.31.7: the upstream answers 400).
	if strings.ContainsFunc(upURI, func(c rune) bool { return c <= ' ' || c == 0x7f }) {
		r.warn(note("proxy_uri_raw", d.Src(), "uri", upURI))
	}
	target := upURI
	if kind == "proxy" || kind == "grpc" {
		if scheme == "" {
			scheme = "http"
		}
		target = scheme + "://" + host + upURI
	}
	params := []string{"directive", d.Name, "target", target, "how", how, "uri", r.uri}
	if r.loc != nil {
		params = append(params, "location", r.loc.Label())
	}
	if kind != "proxy" && kind != "grpc" {
		target = host
		params = append(params[:2], params[4:]...)
		params = append(params, "target", host)
	}
	r.step("content", "content_"+kind, lvlFinal, d.Src(), params...)
	res := r.result(kind, 0)
	res.StatusFromUp = true
	res.Handler, res.HandlerSrc = d.String(), d.Src()
	res.Target = target
	hostOnly, _ := splitHostPort(host)
	if up, ok := r.cfg.Upstreams[hostOnly]; ok {
		res.Upstream = up.Name
		res.UpstreamServers = up.Servers
	}
	switch kind {
	case "proxy":
		hdrs := r.effAll("proxy_set_header")
		seen := map[string]bool{}
		for _, h := range hdrs {
			if len(h.Args) == 2 {
				seen[strings.ToLower(h.Args[0])] = true
				res.Params = append(res.Params, Header{Name: h.Args[0], Value: r.expand(h.Args[1])})
			}
		}
		if !seen["host"] {
			res.Params = append([]Header{{Name: "Host", Value: host}}, res.Params...)
		}
		if !seen["connection"] {
			res.Params = append(res.Params, Header{Name: "Connection", Value: "close"})
		}
	case "grpc":
		for _, h := range r.effAll("grpc_set_header") {
			if len(h.Args) == 2 {
				res.Params = append(res.Params, Header{Name: h.Args[0], Value: r.expand(h.Args[1])})
			}
		}
	default:
		for _, h := range r.effAll(kind + "_param") {
			if len(h.Args) >= 2 {
				res.Params = append(res.Params, Header{Name: h.Args[0], Value: r.expand(h.Args[1])})
			}
		}
	}
	if r.forceStatus > 0 {
		res.Status = r.forceStatus
		res.StatusFromUp = false
	}
	return res
}

func (r *run) fcgiScript() string {
	if r.fcgiScriptNm != "" {
		return r.fcgiScriptNm
	}
	s := r.uri
	if strings.HasSuffix(s, "/") {
		if d, _ := r.eff("fastcgi_index"); d != nil && len(d.Args) > 0 {
			s += d.Args[0]
		}
	}
	return s
}

func (r *run) fastcgi(d *Directive) *Result {
	if len(d.Args) == 0 {
		r.warn(note("directive_bad", d.Src(), "directive", d.Name))
		return r.finish(500, d.Src())
	}
	if sp := local(r.loc.D.Block, "fastcgi_split_path_info"); sp != nil && len(sp.Args) == 1 {
		re, err := r.regex(sp.Args[0], false)
		if err == nil {
			m, _ := re.Exec(r.uri)
			if m != nil && len(m.Groups) > 2 {
				r.fcgiScriptNm, r.fcgiPathInfo = m.Groups[1], m.Groups[2]
				r.step("content", "fastcgi_split", lvlInfo, sp.Src(), "script", m.Groups[1], "path_info", m.Groups[2])
			} else {
				r.step("content", "fastcgi_split_nomatch", lvlSkip, sp.Src(), "uri", r.uri)
			}
		} else {
			r.warn(note("regex_bad", sp.Src(), "regex", sp.Args[0], "error", err.Error()))
		}
	}
	target := r.expand(d.Args[0])
	res := r.result("fastcgi", 0)
	res.StatusFromUp = true
	res.Handler, res.HandlerSrc = d.String(), d.Src()
	res.Target = target
	if up, ok := r.cfg.Upstreams[target]; ok {
		res.Upstream = up.Name
		res.UpstreamServers = up.Servers
	}
	params := r.effAll("fastcgi_param")
	script := ""
	for _, p := range params {
		if len(p.Args) >= 2 {
			v := r.expand(p.Args[1])
			if p.Args[0] == "SCRIPT_FILENAME" {
				script = v
			}
			res.Params = append(res.Params, Header{Name: p.Args[0], Value: v})
		}
	}
	if len(params) == 0 {
		r.warn(note("fastcgi_no_params", d.Src()))
	}
	r.step("content", "content_fastcgi", lvlFinal, d.Src(), "target", target, "script", script, "uri", r.uri)
	if r.forceStatus > 0 {
		res.Status = r.forceStatus
		res.StatusFromUp = false
	}
	return res
}

var addHeaderCodes = []int{200, 201, 204, 206, 301, 302, 303, 304, 307, 308}

// addHeaders lists the add_header headers nginx would add for status.
func (r *run) addHeaders(status int) []Header {
	var out []Header
	for _, d := range r.effAll("add_header") {
		if len(d.Args) < 2 {
			continue
		}
		always := len(d.Args) > 2 && d.Args[2] == "always"
		if !always && status != 0 && !slices.Contains(addHeaderCodes, status) {
			continue
		}
		out = append(out, Header{Name: d.Args[0], Value: r.expand(d.Args[1])})
	}
	return out
}

// snapshot lists the variables a user usually wants to see.
func (r *run) snapshot() []Header {
	if r.u == nil {
		return []Header{}
	}
	out := []Header{
		{Name: "$request_uri", Value: r.u.requestURI},
		{Name: "$uri", Value: r.uri},
		{Name: "$args", Value: r.args},
		{Name: "$host", Value: r.getVarQuiet("host")},
		{Name: "$scheme", Value: r.u.scheme},
		{Name: "$request_method", Value: r.method},
	}
	if r.server != nil {
		out = append(out, Header{Name: "$server_name", Value: r.serverName()})
		root, _ := r.docRoot()
		p, _ := r.mapURIToPath(r.uri)
		out = append(out, Header{Name: "$document_root", Value: root}, Header{Name: "$request_filename", Value: p})
	}
	if len(r.caps) > 1 {
		for i, c := range r.caps[1:] {
			out = append(out, Header{Name: "$" + strconv.Itoa(i+1), Value: c})
		}
	}
	var names []string
	for k := range r.vars {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		out = append(out, Header{Name: "$" + k, Value: r.vars[k]})
	}
	names = names[:0]
	for k := range r.mapCache {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		out = append(out, Header{Name: "$" + k + " (map)", Value: r.mapCache[k]})
	}
	return out
}

func (r *run) getVarQuiet(name string) string {
	v, _ := r.builtin(name)
	return v
}
