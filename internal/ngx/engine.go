package ngx

import (
	"slices"
	"strconv"
	"strings"
)

// Step is one decision in the trace.
type Step struct {
	Phase      string            `json:"phase"`
	Code       string            `json:"code"`
	Level      string            `json:"level"`
	Params     map[string]string `json:"params,omitempty"`
	Src        *Src              `json:"src,omitempty"`
	Depth      int               `json:"depth"`
	Candidates []Candidate       `json:"candidates,omitempty"`
}

// Candidate is one server or location that was considered.
type Candidate struct {
	Label   string `json:"label"`
	Kind    string `json:"kind"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail,omitempty"`
	Src     *Src   `json:"src,omitempty"`
	Depth   int    `json:"depth"`
}

// Step levels.
const (
	lvlInfo  = "info"
	lvlMatch = "match"
	lvlSkip  = "skip"
	lvlWarn  = "warn"
	lvlError = "error"
	lvlFinal = "final"
)

// Ref names a server or location block.
type Ref struct {
	Label string `json:"label"`
	Src   *Src   `json:"src,omitempty"`
}

// Result is the outcome of a trace.
type Result struct {
	Kind            string   `json:"kind"` // proxy, fastcgi, uwsgi, scgi, grpc, memcached, static, autoindex, return, redirect, error, close, module, no_server, no_config
	Status          int      `json:"status"`
	StatusFromUp    bool     `json:"status_from_upstream,omitempty"`
	Server          *Ref     `json:"server,omitempty"`
	Location        *Ref     `json:"location,omitempty"`
	Handler         string   `json:"handler,omitempty"`
	HandlerSrc      *Src     `json:"handler_src,omitempty"`
	Method          string   `json:"method"`
	URI             string   `json:"uri"`
	Args            string   `json:"args"`
	Target          string   `json:"target,omitempty"`
	Upstream        string   `json:"upstream,omitempty"`
	UpstreamServers []string `json:"upstream_servers,omitempty"`
	Body            string   `json:"body,omitempty"`
	Headers         []Header `json:"headers,omitempty"`
	Params          []Header `json:"params,omitempty"`
	Internal        bool     `json:"internal"`
	Redirects       int      `json:"redirects"`
	Steps           []Step   `json:"steps"`
	Notes           []Note   `json:"notes"`
	Vars            []Header `json:"vars"`
}

type phase int

const (
	phServerRewrite phase = iota
	phFindConfig
	phLocRewrite
	phAccess
	phTryFiles
	phContent
)

type outcome int

const (
	outNext outcome = iota
	outLast
	outBreak
)

const maxURIChanges = 10

type run struct {
	cfg        *Config
	req        Request
	u          *parsedURL
	fs         *fsView
	headers    map[string]string
	method     string
	remoteAddr string
	realipAddr string // the connection address when realip replaced it
	quotedURI  bool

	steps []Step
	notes []Note
	depth int

	server *Server
	loc    *Location
	ifCtx  *Directive

	uri, args     string
	caps          []string
	vars          map[string]string
	mapCache      map[string]string
	mapBusy       map[string]bool
	unknownVars   map[string]bool
	internal      bool
	validUnparsed bool
	validLocation bool
	uriChanged    bool
	uriChanges    int
	errorPage     bool
	forceStatus   int // set by error_page; -1 means "the target decides"
	errStatus     int // r->err_status, for $status
	respStatus    int // r->headers_out.status, for $status
	redirects     int
	requestID     string
	proxyHost     string
	fcgiScriptNm  string
	fcgiPathInfo  string
	reCache       map[string]*Regex
	lastReason    string
	recursion     int
}

// Trace runs req through cfg and explains every step.
func Trace(cfg *Config, req Request) *Result {
	r := &run{
		cfg: cfg, req: req, fs: newFSView(req.FS),
		vars: map[string]string{}, mapCache: map[string]string{}, mapBusy: map[string]bool{},
		unknownVars: map[string]bool{}, reCache: map[string]*Regex{}, uriChanges: maxURIChanges + 1,
	}
	r.fs.mount(cfg.Mounted)
	res := r.start()
	res.Steps = r.steps
	res.Notes = r.notes
	if res.Notes == nil {
		res.Notes = []Note{}
	}
	if res.Method == "" {
		res.Method = r.method
	}
	res.Vars = r.snapshot()
	return res
}

func (r *run) step(ph, code, level string, src *Src, kv ...string) *Step {
	s := Step{Phase: ph, Code: code, Level: level, Src: src, Depth: r.depth}
	if len(kv) > 0 {
		s.Params = map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			s.Params[kv[i]] = kv[i+1]
		}
	}
	if len(r.steps) < 3000 {
		r.steps = append(r.steps, s)
		return &r.steps[len(r.steps)-1]
	}
	return &s
}

func (r *run) warn(n Note) {
	for _, o := range r.notes {
		if o.Code == n.Code && o.Src.String() == n.Src.String() && mapsEqual(o.Params, n.Params) {
			return
		}
	}
	r.notes = append(r.notes, n)
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func (r *run) start() *Result {
	r.method = strings.ToUpper(strings.TrimSpace(r.req.Method))
	if r.method == "" {
		r.method = "GET"
	}
	r.remoteAddr = strings.TrimSpace(r.req.RemoteAddr)
	if r.remoteAddr == "" {
		r.remoteAddr = "127.0.0.1"
	}
	r.headers = map[string]string{}
	for _, h := range r.req.Headers {
		n := strings.ToLower(strings.TrimSpace(h.Name))
		if n == "" {
			continue
		}
		if old, ok := r.headers[n]; ok && n == "cookie" {
			r.headers[n] = old + "; " + h.Value
		} else {
			r.headers[n] = strings.TrimSpace(h.Value)
		}
	}
	if r.cfg == nil || r.cfg.HTTP == nil || len(r.cfg.Servers) == 0 {
		r.step("request", "no_config", lvlError, nil)
		return &Result{Kind: "no_config"}
	}
	u, err := parseURL(r.req.URL)
	if err != nil {
		r.step("request", "url_bad", lvlError, nil, "url", r.req.URL)
		return &Result{Kind: "error", Status: 400}
	}
	if h := r.headers["host"]; h != "" {
		host, _ := splitHostPort(h)
		u.host = h
		u.hostname = strings.TrimSuffix(strings.ToLower(host), ".")
	}
	r.u = u
	r.quotedURI = strings.Contains(u.path, "%")
	r.step("request", "request", lvlInfo, nil, "method", r.method, "scheme", u.scheme, "host", u.hostname,
		"port", strconv.Itoa(u.port), "request_uri", u.requestURI, "remote_addr", r.remoteAddr)
	if u.encoded {
		r.step("request", "url_encoded", lvlWarn, nil, "request_uri", u.requestURI)
	}

	if !r.selectServer() {
		return &Result{Kind: "no_server", URI: u.path, Args: u.args}
	}
	r.realIP()
	merge := true
	if d, _ := r.eff("merge_slashes"); d != nil && len(d.Args) > 0 && d.Args[0] == "off" {
		merge = false
	}
	norm, err := normalizeURI(u.path, merge)
	r.args = u.args
	r.validUnparsed = true
	if err != nil {
		r.uri = u.path
		r.step("uri", "uri_bad", lvlError, nil, "uri", u.path)
		return r.finish(400, nil)
	}
	r.uri = norm
	if norm != u.path {
		r.step("uri", "uri_normalized", lvlInfo, nil, "from", u.path, "to", norm)
	}
	return r.loop(phServerRewrite)
}

func (r *run) result(kind string, status int) *Result {
	res := &Result{Kind: kind, Status: status, Method: r.method, URI: r.uri, Args: r.args,
		Internal: r.internal, Redirects: r.redirects}
	if r.server != nil {
		res.Server = &Ref{Label: serverLabel(r.server), Src: r.server.D.Src()}
	}
	if r.loc != nil {
		res.Location = &Ref{Label: r.loc.Label(), Src: r.loc.D.Src()}
	}
	if r.forceStatus > 0 && kind != "redirect" && kind != "close" {
		res.Status = r.forceStatus
	}
	res.Headers = r.addHeaders(res.Status)
	return res
}

func serverLabel(s *Server) string {
	names := strings.Join(s.Names, " ")
	if names == "" {
		names = `""`
	}
	var ls []string
	for _, l := range s.Listens {
		ls = append(ls, listenLabel(l))
	}
	return names + " (" + strings.Join(ls, ", ") + ")"
}

func listenLabel(l Listen) string {
	s := strconv.Itoa(l.Port)
	if l.Addr != "*" {
		s = l.Addr + ":" + s
	}
	if l.SSL {
		s += " ssl"
	}
	if l.DefaultServer {
		s += " default_server"
	}
	return s
}

// portFallback handles a URL without a port when nothing listens on 80
// (or 443): configs behind a balancer listen on 8080 and the like, and the
// URL people type is the public one. The request goes to the port of the
// server whose server_name matches the host, else to the most used port.
// nginx itself would refuse the connection, so the step says so.
func (r *run) portFallback() {
	if r.u.portGiven || len(r.cfg.Servers) == 0 {
		return
	}
	count := map[int]int{}
	for _, s := range r.cfg.Servers {
		for _, l := range s.Listens {
			if l.Port == r.u.port {
				return
			}
			count[l.Port]++
		}
	}
	wantSSL := r.u.scheme == "https"
	pick := func(s *Server) int {
		best := 0
		for _, l := range s.Listens {
			if best == 0 || (l.SSL == wantSSL && l.Port < best) {
				best = l.Port
			}
		}
		return best
	}
	port, why, name := 0, "common", ""
	host := r.u.hostname
	for _, s := range r.cfg.Servers {
		for _, n := range s.Names {
			if n == host || (host != "" && !strings.HasPrefix(n, "~") && wildMatch(n, host) > 0) {
				port, why, name = pick(s), "name", n
				break
			}
		}
		if port != 0 {
			break
		}
	}
	if port == 0 {
		for _, s := range r.cfg.Servers {
			for _, re := range s.regexNms {
				if m, err := re.re.Exec(host); err == nil && m != nil {
					port, why, name = pick(s), "name", re.name
					break
				}
			}
			if port != 0 {
				break
			}
		}
	}
	if port == 0 {
		for p, n := range count {
			if n > count[port] || (n == count[port] && p < port) {
				port = p
			}
		}
	}
	r.step("server", "port_fallback", lvlWarn, nil, "from", strconv.Itoa(r.u.port), "to", strconv.Itoa(port), "why", why, "name", name)
	r.u.port = port
}

// selectServer picks the virtual server like ngx_http_find_virtual_server.
func (r *run) selectServer() bool {
	r.portFallback()
	port := r.u.port
	var onPort []*Server
	addrs := map[string]bool{}
	for _, s := range r.cfg.Servers {
		for _, l := range s.Listens {
			if l.Port == port {
				onPort = append(onPort, s)
				addrs[l.Addr] = true
				break
			}
		}
	}
	st := r.step("server", "server_search", lvlInfo, nil, "host", r.u.hostname, "port", strconv.Itoa(port))
	cands := make([]Candidate, 0, len(r.cfg.Servers))
	if len(onPort) == 0 {
		for _, s := range r.cfg.Servers {
			cands = append(cands, Candidate{Label: serverLabel(s), Kind: "server", Outcome: "other_port", Src: s.D.Src()})
		}
		st.Candidates = cands
		r.step("server", "server_none", lvlError, nil, "port", strconv.Itoa(port))
		return false
	}
	if len(addrs) > 1 {
		r.warn(note("listen_addrs", nil, "port", strconv.Itoa(port)))
	}
	host := r.u.hostname
	var chosen *Server
	reason, matched := "", ""
	// 1. exact names
	for _, s := range onPort {
		if slices.Contains(s.Names, host) {
			chosen, reason, matched = s, "exact", host
			break
		}
	}
	// 2. leading wildcards, 3. trailing wildcards: the longest match wins
	if chosen == nil && host != "" {
		for _, kind := range []string{"head", "tail"} {
			best := 0
			for _, s := range onPort {
				for _, n := range s.Names {
					isHead := strings.HasPrefix(n, "*.") || strings.HasPrefix(n, ".")
					isTail := strings.HasSuffix(n, ".*")
					if (kind == "head" && !isHead) || (kind == "tail" && !isTail) {
						continue
					}
					if l := wildMatch(n, host); l > best {
						best, chosen, matched = l, s, n
						reason = "wildcard_" + kind
					}
				}
			}
			if chosen != nil {
				break
			}
		}
	}
	// 4. regular expressions in config order
	if chosen == nil {
	regex:
		for _, s := range onPort {
			for _, re := range s.regexNms {
				m, err := re.re.Exec(host)
				if err != nil {
					r.warn(note("regex_timeout", re.src, "regex", re.re.Src))
					continue
				}
				if m != nil {
					r.setCaps(m)
					chosen, reason, matched = s, "regex", re.name
					break regex
				}
			}
		}
	}
	// 5. default server of the listen socket
	if chosen == nil {
		for _, s := range onPort {
			for _, l := range s.Listens {
				if l.Port == port && l.DefaultServer {
					chosen, reason = s, "default_server"
					break
				}
			}
			if chosen != nil {
				break
			}
		}
		if chosen == nil {
			chosen, reason = onPort[0], "first_on_port"
		}
	}
	for _, s := range r.cfg.Servers {
		c := Candidate{Label: serverLabel(s), Kind: "server", Src: s.D.Src()}
		switch {
		case s == chosen:
			c.Outcome = "selected"
			c.Detail = matched
		case !slices.Contains(onPort, s):
			c.Outcome = "other_port"
		default:
			c.Outcome = "no_match"
		}
		cands = append(cands, c)
	}
	st.Candidates = cands
	r.server = chosen
	r.step("server", "server_selected", lvlMatch, chosen.D.Src(), "server", serverLabel(chosen), "reason", reason, "name", matched)
	return true
}

func (r *run) loop(ph phase) *Result {
	r.recursion++
	defer func() { r.recursion-- }()
	if r.recursion > 40 {
		return r.cycleError(nil)
	}
	for guard := 0; guard < 100; guard++ {
		switch ph {
		case phServerRewrite:
			r.loc, r.ifCtx = nil, nil
			if hasRewriteDirectives(r.server.D.Block) {
				r.step("rewrite", "phase_server_rewrite", lvlInfo, r.server.D.Src())
				r.depth++
				_, res := r.execRewrite(r.server.D.Block, true)
				r.depth--
				if res != nil {
					return res
				}
			}
			ph = phFindConfig
		case phFindConfig:
			loc, redirect := r.findConfig()
			if redirect != nil {
				target := r.uri + "/"
				if r.args != "" {
					target += "?" + r.args
				}
				r.loc = redirect
				r.step("location", "auto_redirect", lvlFinal, redirect.D.Src(), "location", redirect.Label(), "target", target)
				return r.redirect(301, r.absoluteURL(target))
			}
			r.loc, r.ifCtx = loc, nil
			r.validLocation = true
			r.uriChanged = false
			if loc != nil && hasDirective(loc.D.Block, "internal") && !r.internal {
				r.step("location", "location_internal", lvlError, directiveSrc(loc.D.Block, "internal"))
				return r.finish(404, nil)
			}
			ph = phLocRewrite
		case phLocRewrite:
			if r.loc == nil || !hasRewriteDirectives(r.loc.D.Block) {
				ph = phAccess
				continue
			}
			r.step("rewrite", "phase_location_rewrite", lvlInfo, r.loc.D.Src(), "location", r.loc.Label())
			r.depth++
			o, res := r.execRewrite(r.loc.D.Block, false)
			r.depth--
			if res != nil {
				return res
			}
			if o == outLast || (o == outNext && r.uriChanged) {
				if !r.decChanges() {
					return r.cycleError(nil)
				}
				r.redirects++
				r.step("rewrite", "research", lvlInfo, nil, "uri", r.uri)
				ph = phFindConfig
				continue
			}
			ph = phAccess
		case phAccess:
			if res := r.access(); res != nil {
				return res
			}
			ph = phTryFiles
		case phTryFiles:
			res, done := r.tryFiles()
			if done {
				return res
			}
			ph = phContent
		case phContent:
			return r.content()
		}
	}
	return r.cycleError(nil)
}

func (r *run) decChanges() bool {
	r.uriChanges--
	return r.uriChanges > 0
}

func (r *run) cycleError(src *Src) *Result {
	r.step("finish", "cycle", lvlError, src, "limit", strconv.Itoa(maxURIChanges))
	return r.result("error", 500)
}

func hasRewriteDirectives(ds []*Directive) bool {
	for _, d := range ds {
		switch d.Name {
		case "rewrite", "return", "set", "if", "break":
			return true
		}
	}
	return false
}

func hasDirective(ds []*Directive, name string) bool {
	return directiveSrc(ds, name) != nil
}

func directiveSrc(ds []*Directive, name string) *Src {
	for _, d := range ds {
		if d.Name == name {
			if s := d.Src(); s != nil {
				return s
			}
			return &Src{}
		}
	}
	return nil
}

func local(ds []*Directive, name string) *Directive {
	for _, d := range ds {
		if d.Name == name {
			return d
		}
	}
	return nil
}

// levels returns the directive blocks from the innermost (active if,
// location, its parents) to the server and http blocks.
func (r *run) levels() [][]*Directive {
	var out [][]*Directive
	if r.ifCtx != nil {
		out = append(out, r.ifCtx.Block)
	}
	for l := r.loc; l != nil; l = l.Parent {
		out = append(out, l.D.Block)
	}
	if r.server != nil {
		out = append(out, r.server.D.Block)
	}
	if r.cfg.HTTP != nil {
		out = append(out, r.cfg.HTTP.Block)
	}
	return out
}

// eff returns the nearest definition of an inherited directive.
func (r *run) eff(name string) (*Directive, int) {
	for i, ds := range r.levels() {
		if d := local(ds, name); d != nil {
			return d, i
		}
	}
	return nil, -1
}

// effAll returns all definitions of an array directive (add_header,
// error_page, ...) from the nearest level that has any of names.
func (r *run) effAll(names ...string) []*Directive {
	for _, ds := range r.levels() {
		var out []*Directive
		for _, d := range ds {
			if slices.Contains(names, d.Name) {
				out = append(out, d)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

// findConfig runs the location search. It returns the location (nil when
// nothing matched and the server-level config is used) or, for the
// auto-redirect case, the location that caused the redirect.
func (r *run) findConfig() (loc, redirect *Location) {
	st := r.step("location", "location_search", lvlInfo, nil, "uri", r.uri)
	var cands []Candidate
	sel, rc := r.findLocation(r.server.Static, r.server.Regex, 0, &cands)
	st.Candidates = cands
	switch {
	case rc == rcRedirect:
		return nil, sel
	case sel == nil:
		r.step("location", "location_none", lvlWarn, r.server.D.Src())
	default:
		r.step("location", "location_selected", lvlMatch, sel.D.Src(), "location", sel.Label(), "reason", r.lastReason)
		if len(r.caps) > 1 && (sel.Mod == "~" || sel.Mod == "~*") {
			r.step("location", "captures", lvlInfo, sel.D.Src(), "captures", capsList(r.caps))
		}
	}
	return sel, nil
}

func capsList(caps []string) string {
	var parts []string
	for i, c := range caps {
		if i == 0 {
			continue
		}
		parts = append(parts, "$"+strconv.Itoa(i)+"="+strconv.Quote(c))
	}
	return strings.Join(parts, " ")
}

const (
	rcDeclined = iota
	rcAgain
	rcOK
	rcRedirect
)

func locKind(l *Location) string {
	switch l.Mod {
	case "=":
		return "exact"
	case "^~":
		return "noregex"
	case "~":
		return "regex"
	case "~*":
		return "regex_ci"
	}
	return "prefix"
}

// findLocation follows ngx_http_core_find_location: exact match, else the
// longest prefix (searching its nested locations), then regexes in order
// unless the prefix has ^~.
func (r *run) findLocation(static, regex []*Location, depth int, cands *[]Candidate) (*Location, int) {
	uri := r.uri
	add := func(l *Location, outcome, detail string) {
		*cands = append(*cands, Candidate{Label: l.Label(), Kind: locKind(l), Outcome: outcome, Detail: detail, Src: l.D.Src(), Depth: depth})
	}
	// exact
	for _, l := range static {
		if l.Mod == "=" && l.Name == uri {
			add(l, "exact_match", "")
			for _, o := range static {
				if o != l {
					add(o, "not_checked", "")
				}
			}
			for _, o := range regex {
				add(o, "not_checked", "")
			}
			r.lastReason = "exact"
			return l, rcOK
		}
	}
	// auto redirect: "location /dir/ { proxy_pass ...; }" and a request for "/dir"
	for _, l := range static {
		if l.autoRedi && l.Name == uri+"/" {
			add(l, "auto_redirect", "")
			return l, rcRedirect
		}
	}
	var best *Location
	for _, l := range static {
		if l.Mod != "=" && strings.HasPrefix(uri, l.Name) && (best == nil || len(l.Name) > len(best.Name)) {
			best = l
		}
	}
	for _, l := range static {
		switch {
		case l == best:
			add(l, "longest_prefix", "")
		case l.Mod == "=":
			add(l, "no_match", "")
		case strings.HasPrefix(uri, l.Name):
			add(l, "shorter_prefix", "")
		default:
			add(l, "no_match", "")
		}
	}
	sel, rc := (*Location)(nil), rcDeclined
	noregex := false
	if best != nil {
		sel, rc = best, rcAgain
		r.lastReason = "prefix"
		noregex = best.Mod == "^~"
		if len(best.Static)+len(best.Regex) > 0 {
			n, nrc := r.findLocation(best.Static, best.Regex, depth+1, cands)
			if n != nil {
				sel = n
			}
			if nrc == rcOK || nrc == rcRedirect {
				return sel, nrc
			}
			if n != nil && n != best {
				r.lastReason = "nested_prefix"
			} else {
				r.lastReason = "prefix"
			}
			rc = nrc
		}
		if noregex {
			for _, l := range regex {
				add(l, "skipped_noregex", "")
			}
			r.lastReason = "noregex"
			return sel, rcOK
		}
	}
	for i, l := range regex {
		if l.Re == nil {
			add(l, "regex_error", l.ReErr)
			continue
		}
		m, err := l.Re.Exec(uri)
		if err != nil {
			add(l, "regex_error", err.Error())
			continue
		}
		if m == nil {
			add(l, "regex_no_match", "")
			continue
		}
		r.setCaps(m)
		add(l, "regex_match", capsList(m.Groups))
		for _, o := range regex[i+1:] {
			add(o, "not_checked", "")
		}
		r.lastReason = "regex"
		if len(l.Static)+len(l.Regex) > 0 {
			if n, _ := r.findLocation(l.Static, l.Regex, depth+1, cands); n != nil {
				r.lastReason = "nested_in_regex"
				return n, rcOK
			}
		}
		return l, rcOK
	}
	return sel, rc
}
