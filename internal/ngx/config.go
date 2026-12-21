package ngx

import (
	"path"
	"slices"
	"strconv"
	"strings"
)

// NginxPrefix is the prefix of packaged nginx builds (--prefix=/etc/nginx):
// relative root, alias and include paths are resolved against it.
const NginxPrefix = "/etc/nginx/"

// prefixed makes a relative file path absolute, like ngx_conf_full_name.
func prefixed(p string) string {
	if p == "" || strings.HasPrefix(p, "/") {
		return p
	}
	return NginxPrefix + p
}

// Note is a message with a stable code (translated by the UI) and
// parameters, optionally pointing to a config line.
type Note struct {
	Code   string            `json:"code"`
	Params map[string]string `json:"params,omitempty"`
	Src    *Src              `json:"src,omitempty"`
}

func note(code string, src *Src, kv ...string) Note {
	n := Note{Code: code, Src: src}
	if len(kv) > 0 {
		n.Params = map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			n.Params[kv[i]] = kv[i+1]
		}
	}
	return n
}

// Config is a loaded configuration ready for tracing.
type Config struct {
	Entry   string    `json:"entry"`
	Prefix  string    `json:"prefix"`
	Wrapped string    `json:"wrapped,omitempty"` // "", "http" or "server": what was added around a snippet
	Files   []string  `json:"files"`             // files that took part, in read order
	Notes   []Note    `json:"notes"`
	Servers []*Server `json:"-"`
	// Mounted lists the uploaded files as nginx would see them on disk:
	// the folder of the main file becomes NginxPrefix.
	Mounted   []string             `json:"-"`
	Maps      map[string]*Map      `json:"-"`
	Geos      map[string]*Geo      `json:"-"`
	Upstreams map[string]*Upstream `json:"-"`
	HTTP      *Directive           `json:"-"`
	Root      []*Directive         `json:"-"`
}

// Server is a server block of the http context.
type Server struct {
	Index    int
	D        *Directive
	Listens  []Listen
	Names    []string
	Static   []*Location // exact and prefix locations, config order
	Regex    []*Location
	Named    map[string]*Location
	regexNms []*serverNameRe
}

type serverNameRe struct {
	name string
	re   *Regex
	src  *Src
}

// Listen is one listen directive.
type Listen struct {
	Addr          string `json:"addr"`
	Port          int    `json:"port"`
	DefaultServer bool   `json:"default_server"`
	SSL           bool   `json:"ssl"`
	Implicit      bool   `json:"implicit,omitempty"`
	Src           *Src   `json:"src,omitempty"`
}

// Location is a location block (or a nested one).
type Location struct {
	D        *Directive
	Mod      string // "", "=", "^~", "~", "~*", "@"
	Name     string
	Re       *Regex
	Parent   *Location // nil for server-level locations
	Server   *Server
	Static   []*Location
	Regex    []*Location
	ReErr    string
	autoRedi bool
}

// Label is how the location looks in the config, e.g. "~* \.php$".
func (l *Location) Label() string {
	if l.Mod == "" {
		return l.Name
	}
	if l.Mod == "@" {
		return "@" + l.Name
	}
	return l.Mod + " " + l.Name
}

// Map is a map block.
type Map struct {
	D         *Directive
	Source    string
	Var       string
	Default   *mapEntry
	Exact     map[string]*mapEntry
	Wild      []*mapEntry // hostnames: "*.x", ".x", "x.*"
	Regex     []*mapEntry
	Hostnames bool
	Volatile  bool
}

type mapEntry struct {
	key   string
	value string
	re    *Regex
	src   *Src
}

// Upstream is an upstream block.
type Upstream struct {
	D       *Directive
	Name    string
	Servers []string
}

// Load reads the configuration from fs. entry is the main file; when it is
// empty Load picks nginx.conf, the first file of an "nginx -T" dump, or
// combines all files that no other file includes.
func Load(fs *FileSet, entry string) (*Config, error) {
	cfg := &Config{Maps: map[string]*Map{}, Geos: map[string]*Geo{}, Upstreams: map[string]*Upstream{}}
	if fs.Len() == 0 {
		return cfg, nil
	}
	paths := fs.Paths()
	if entry != "" {
		if _, ok := fs.Get(entry); !ok {
			entry = ""
		}
	}
	if entry == "" {
		entry = pickEntry(paths)
	}
	readOrder := []string{}
	inc := func(prefix string) Includer {
		return func(pattern, from string, line int) ([]IncludedFile, error) {
			src := &Src{File: from, Line: line}
			found, via := fs.resolve(pattern, prefix, from)
			if len(found) == 0 {
				if hasGlob(pattern) {
					cfg.Notes = append(cfg.Notes, note("include_glob_empty", src, "pattern", pattern))
				} else {
					cfg.Notes = append(cfg.Notes, note("include_missing", src, "pattern", pattern))
				}
				return nil, nil
			}
			if via != pattern && via != joinRel(prefix, pattern) {
				cfg.Notes = append(cfg.Notes, note("include_mapped", src, "pattern", pattern, "via", via))
			}
			out := make([]IncludedFile, 0, len(found))
			for _, p := range found {
				c, _ := fs.Get(p)
				readOrder = append(readOrder, p)
				out = append(out, IncludedFile{Path: p, Content: c})
			}
			return out, nil
		}
	}

	var root []*Directive
	if entry != "" {
		cfg.Entry = entry
		cfg.Prefix = dirOf(entry)
		readOrder = append(readOrder, entry)
		content, _ := fs.Get(entry)
		ds, err := Parse(entry, content, inc(cfg.Prefix))
		if err != nil {
			return nil, err
		}
		root = ds
	} else {
		prefix := commonDir(paths)
		cfg.Prefix = prefix
		roots, err := rootFiles(fs, paths, prefix)
		if err != nil {
			return nil, err
		}
		for _, p := range roots {
			readOrder = append(readOrder, p)
			content, _ := fs.Get(p)
			ds, err := Parse(p, content, inc(prefix))
			if err != nil {
				return nil, err
			}
			root = append(root, ds...)
		}
		if len(roots) > 1 {
			cfg.Notes = append(cfg.Notes, note("entry_combined", nil, "count", strconv.Itoa(len(roots))))
		}
	}
	seen := map[string]bool{}
	for _, p := range readOrder {
		if !seen[p] {
			seen[p] = true
			cfg.Files = append(cfg.Files, p)
		}
	}
	for _, p := range paths {
		// Pages, htpasswd files, keys and the like are not meant to be
		// included; only a forgotten *.conf is worth a warning.
		if !seen[p] && strings.HasSuffix(p, ".conf") {
			cfg.Notes = append(cfg.Notes, note("file_unused", nil, "file", p))
		}
	}
	for _, p := range paths {
		if rel, ok := strings.CutPrefix(p, cfg.Prefix+"/"); ok || cfg.Prefix == "" {
			if cfg.Prefix == "" {
				rel = p
			}
			cfg.Mounted = append(cfg.Mounted, NginxPrefix+strings.TrimPrefix(rel, "/"))
		}
	}
	root, cfg.Wrapped = fixContext(root)
	cfg.Root = root
	cfg.build()
	return cfg, nil
}

func dirOf(p string) string {
	d := path.Dir(p)
	if d == "." {
		return ""
	}
	return d
}

func pickEntry(paths []string) string {
	best := ""
	for _, p := range paths {
		if path.Base(p) == "nginx.conf" {
			if best == "" || strings.Count(p, "/") < strings.Count(best, "/") {
				best = p
			}
		}
	}
	if best == "" && len(paths) == 1 {
		best = paths[0]
	}
	return best
}

func commonDir(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	dir := dirOf(paths[0])
	for _, p := range paths[1:] {
		for dir != "" && !strings.HasPrefix(p, dir+"/") {
			dir = dirOf(dir)
			if dir == "/" {
				dir = ""
			}
		}
	}
	return dir
}

// rootFiles returns the files that no other file includes.
func rootFiles(fs *FileSet, paths []string, prefix string) ([]string, error) {
	included := map[string]bool{}
	for _, p := range paths {
		c, _ := fs.Get(p)
		ds, err := Parse(p, c, nil)
		if err != nil {
			return nil, err
		}
		walk(ds, func(d *Directive) {
			if d.Name == "include" && len(d.Args) == 1 {
				found, _ := fs.resolve(d.Args[0], prefix, p)
				for _, f := range found {
					if f != p {
						included[f] = true
					}
				}
			}
		})
	}
	var roots []string
	for _, p := range paths {
		if !included[p] {
			roots = append(roots, p)
		}
	}
	if len(roots) == 0 { // everything includes everything: take all
		roots = paths
	}
	return roots, nil
}

func walk(ds []*Directive, fn func(*Directive)) {
	for _, d := range ds {
		fn(d)
		walk(d.Block, fn)
	}
}

// Directives that only make sense at the top level, in http or in server.
var (
	mainOnly = map[string]bool{
		"events": true, "http": true, "stream": true, "mail": true, "user": true,
		"worker_processes": true, "pid": true, "load_module": true, "worker_rlimit_nofile": true,
		"daemon": true, "master_process": true, "env": true, "pcre_jit": true, "thread_pool": true,
		"worker_cpu_affinity": true, "worker_priority": true, "working_directory": true,
		"lock_file": true, "timer_resolution": true, "worker_shutdown_timeout": true, "google_perftools_profiles": true,
	}
	httpOnly = map[string]bool{
		"server": true, "upstream": true, "map": true, "geo": true, "split_clients": true,
		"log_format": true, "limit_req_zone": true, "limit_conn_zone": true, "proxy_cache_path": true,
		"fastcgi_cache_path": true, "uwsgi_cache_path": true, "scgi_cache_path": true, "types": true,
		"server_names_hash_bucket_size": true, "server_names_hash_max_size": true,
		"variables_hash_max_size": true, "variables_hash_bucket_size": true, "map_hash_bucket_size": true,
		"map_hash_max_size": true, "lua_package_path": true, "lua_shared_dict": true, "init_by_lua_block": true,
		"js_import": true, "js_path": true, "perl_modules": true, "perl_require": true,
	}
)

// fixContext wraps snippets so that they form a full configuration: bare
// locations go into a synthetic server, bare servers into a synthetic http.
func fixContext(root []*Directive) ([]*Directive, string) {
	for _, d := range root {
		if d.Name == "http" && d.HasBlock {
			return root, ""
		}
	}
	var top, httpBody, serverBody []*Directive
	hasServer := false
	for _, d := range root {
		switch {
		case mainOnly[d.Name]:
			top = append(top, d)
		case d.Name == "server" && d.HasBlock:
			hasServer = true
			httpBody = append(httpBody, d)
		case httpOnly[d.Name]:
			httpBody = append(httpBody, d)
		default:
			serverBody = append(serverBody, d)
		}
	}
	wrapped := "http"
	if !hasServer {
		wrapped = "server"
	} else {
		// With real servers present, the stray directives are http-level
		// defaults, except locations that need a server of their own.
		var rest []*Directive
		for _, d := range serverBody {
			if d.Name == "location" {
				rest = append(rest, d)
			} else {
				httpBody = append(httpBody, d)
			}
		}
		serverBody = rest
	}
	if len(serverBody) > 0 {
		srv := &Directive{Name: "server", HasBlock: true, Block: append([]*Directive{
			{Name: "listen", Args: []string{"80", "default_server"}},
			{Name: "server_name", Args: []string{"_"}},
		}, serverBody...)}
		httpBody = append(httpBody, srv)
	}
	http := &Directive{Name: "http", HasBlock: true, Block: httpBody}
	return append(top, http), wrapped
}

func (cfg *Config) build() {
	for _, d := range cfg.Root {
		if d.Name == "http" && d.HasBlock {
			cfg.HTTP = d
			break
		}
	}
	if cfg.HTTP == nil {
		cfg.Notes = append(cfg.Notes, note("no_http", nil))
		return
	}
	for _, d := range cfg.HTTP.Block {
		switch d.Name {
		case "server":
			if d.HasBlock {
				cfg.addServer(d)
			}
		case "map":
			cfg.addMap(d)
		case "geo":
			cfg.addGeo(d)
		case "upstream":
			if d.HasBlock && len(d.Args) == 1 {
				u := &Upstream{D: d, Name: d.Args[0]}
				for _, s := range d.Block {
					if s.Name == "server" && len(s.Args) > 0 {
						u.Servers = append(u.Servers, strings.Join(s.Args, " "))
					}
				}
				cfg.Upstreams[u.Name] = u
			}
		case "split_clients", "perl_set", "js_set":
			if len(d.Args) > 0 {
				cfg.Notes = append(cfg.Notes, note("unsupported_var_source", d.Src(), "directive", d.Name, "var", d.Args[len(d.Args)-1]))
			}
		}
	}
	if len(cfg.Servers) == 0 {
		cfg.Notes = append(cfg.Notes, note("no_servers", cfg.HTTP.Src()))
	}
}

func (cfg *Config) addServer(d *Directive) {
	s := &Server{Index: len(cfg.Servers), D: d, Named: map[string]*Location{}}
	for _, c := range d.Block {
		switch c.Name {
		case "listen":
			if l, ok := parseListen(c); ok {
				s.Listens = append(s.Listens, l)
			} else if len(c.Args) > 0 && strings.HasPrefix(c.Args[0], "unix:") {
				cfg.Notes = append(cfg.Notes, note("listen_unix", c.Src()))
			} else {
				cfg.Notes = append(cfg.Notes, note("listen_bad", c.Src(), "value", strings.Join(c.Args, " ")))
			}
		case "server_name":
			for _, n := range c.Args {
				if strings.HasPrefix(n, "~") {
					re, err := CompileRegex(n[1:], false)
					if err != nil {
						cfg.Notes = append(cfg.Notes, note("regex_bad", c.Src(), "regex", n[1:], "error", err.Error()))
						continue
					}
					s.regexNms = append(s.regexNms, &serverNameRe{name: n, re: re, src: c.Src()})
				}
				s.Names = append(s.Names, n)
			}
		case "location":
			if loc := cfg.newLocation(c, s, nil); loc != nil {
				cfg.placeLocation(loc, s, nil)
			}
		}
	}
	if len(s.Listens) == 0 {
		s.Listens = []Listen{{Addr: "*", Port: 80, Implicit: true}}
	}
	cfg.Servers = append(cfg.Servers, s)
}

func parseListen(d *Directive) (Listen, bool) {
	if len(d.Args) == 0 {
		return Listen{}, false
	}
	l := Listen{Addr: "*", Src: d.Src()}
	a := d.Args[0]
	if strings.HasPrefix(a, "unix:") {
		return l, false
	}
	host, port := a, ""
	switch {
	case strings.HasPrefix(a, "["):
		if i := strings.Index(a, "]"); i > 0 {
			host = a[:i+1]
			port = strings.TrimPrefix(a[i+1:], ":")
		}
	case strings.Contains(a, ":"):
		i := strings.LastIndex(a, ":")
		host, port = a[:i], a[i+1:]
	default:
		if _, err := strconv.Atoi(a); err == nil {
			host, port = "*", a
		} else {
			port = "80"
		}
	}
	if port == "" {
		port = "80"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n <= 0 || n > 65535 {
		return l, false
	}
	l.Addr, l.Port = host, n
	if l.Addr == "" {
		l.Addr = "*"
	}
	for _, o := range d.Args[1:] {
		switch o {
		case "default_server", "default":
			l.DefaultServer = true
		case "ssl", "quic":
			l.SSL = true
		}
	}
	return l, true
}

// newLocation parses the head of a location directive.
func (cfg *Config) newLocation(d *Directive, s *Server, parent *Location) *Location {
	if !d.HasBlock || len(d.Args) == 0 || len(d.Args) > 2 {
		cfg.Notes = append(cfg.Notes, note("location_bad", d.Src()))
		return nil
	}
	loc := &Location{D: d, Server: s, Parent: parent}
	if len(d.Args) == 2 {
		loc.Mod, loc.Name = d.Args[0], d.Args[1]
	} else {
		a := d.Args[0]
		switch {
		case strings.HasPrefix(a, "@"):
			loc.Mod, loc.Name = "@", a[1:]
		case strings.HasPrefix(a, "^~"):
			loc.Mod, loc.Name = "^~", a[2:]
		case strings.HasPrefix(a, "~*"):
			loc.Mod, loc.Name = "~*", a[2:]
		case strings.HasPrefix(a, "~"):
			loc.Mod, loc.Name = "~", a[1:]
		case strings.HasPrefix(a, "="):
			loc.Mod, loc.Name = "=", a[1:]
		default:
			loc.Name = a
		}
	}
	switch loc.Mod {
	case "", "=", "^~":
	case "~", "~*":
		re, err := CompileRegex(loc.Name, loc.Mod == "~*")
		if err != nil {
			loc.ReErr = err.Error()
			cfg.Notes = append(cfg.Notes, note("regex_bad", d.Src(), "regex", loc.Name, "error", err.Error()))
		}
		loc.Re = re
	case "@":
		if parent != nil {
			cfg.Notes = append(cfg.Notes, note("named_nested", d.Src(), "name", loc.Name))
		}
	default:
		cfg.Notes = append(cfg.Notes, note("location_bad", d.Src()))
		return nil
	}
	if parent != nil && parent.Mod == "=" {
		cfg.Notes = append(cfg.Notes, note("location_in_exact", d.Src()))
	}
	if parent != nil && (loc.Mod == "" || loc.Mod == "=" || loc.Mod == "^~") &&
		(parent.Mod == "" || parent.Mod == "^~") && !strings.HasPrefix(loc.Name, parent.Name) {
		cfg.Notes = append(cfg.Notes, note("location_outside", d.Src(), "name", loc.Name, "parent", parent.Name))
	}
	for _, c := range d.Block {
		if c.Name == "location" {
			if child := cfg.newLocation(c, s, loc); child != nil {
				cfg.placeLocation(child, s, loc)
			}
		}
		if strings.HasSuffix(c.Name, "_pass") && strings.HasSuffix(loc.Name, "/") && loc.Mod != "~" && loc.Mod != "~*" && loc.Mod != "@" {
			switch c.Name {
			case "proxy_pass", "fastcgi_pass", "uwsgi_pass", "scgi_pass", "memcached_pass", "grpc_pass":
				loc.autoRedi = true
			}
		}
	}
	return loc
}

func (cfg *Config) placeLocation(loc *Location, s *Server, parent *Location) {
	switch loc.Mod {
	case "@":
		if parent == nil {
			s.Named[loc.Name] = loc
		}
	case "~", "~*":
		if parent == nil {
			s.Regex = append(s.Regex, loc)
		} else {
			parent.Regex = append(parent.Regex, loc)
		}
	default:
		list := &s.Static
		if parent != nil {
			list = &parent.Static
		}
		for _, o := range *list {
			if o.Name == loc.Name && (o.Mod == "=") == (loc.Mod == "=") {
				cfg.Notes = append(cfg.Notes, note("location_duplicate", loc.D.Src(), "name", loc.Label(), "other", o.D.Src().String()))
			}
		}
		*list = append(*list, loc)
	}
}

// String formats a source position as file:line.
func (s *Src) String() string {
	if s == nil {
		return ""
	}
	return s.File + ":" + strconv.Itoa(s.Line)
}

func (cfg *Config) addMap(d *Directive) {
	if !d.HasBlock || len(d.Args) != 2 {
		cfg.Notes = append(cfg.Notes, note("map_bad", d.Src()))
		return
	}
	m := &Map{D: d, Source: d.Args[0], Var: strings.TrimPrefix(d.Args[1], "$"), Exact: map[string]*mapEntry{}}
	for _, e := range d.Block {
		switch {
		case e.Name == "hostnames" && len(e.Args) == 0:
			m.Hostnames = true
			continue
		case e.Name == "volatile" && len(e.Args) == 0:
			m.Volatile = true
			continue
		case e.Name == "include":
			continue // already expanded
		}
		if len(e.Args) != 1 {
			cfg.Notes = append(cfg.Notes, note("map_entry_bad", e.Src()))
			continue
		}
		ent := &mapEntry{key: e.Name, value: e.Args[0], src: e.Src()}
		key := e.Name
		switch {
		case key == "default":
			m.Default = ent
		case strings.HasPrefix(key, "~"):
			ci := strings.HasPrefix(key, "~*")
			pat := strings.TrimPrefix(strings.TrimPrefix(key, "~*"), "~")
			re, err := CompileRegex(pat, ci)
			if err != nil {
				cfg.Notes = append(cfg.Notes, note("regex_bad", e.Src(), "regex", pat, "error", err.Error()))
				continue
			}
			ent.re = re
			m.Regex = append(m.Regex, ent)
		case m.Hostnames && (strings.HasPrefix(key, "*.") || strings.HasPrefix(key, ".") || strings.HasSuffix(key, ".*")):
			m.Wild = append(m.Wild, ent)
		default:
			k := strings.TrimPrefix(key, "\\")
			if m.Hostnames {
				k = strings.TrimSuffix(strings.ToLower(k), ".")
			}
			ent.key = k
			m.Exact[k] = ent
		}
	}
	if old, ok := cfg.Maps[m.Var]; ok {
		cfg.Notes = append(cfg.Notes, note("map_duplicate", d.Src(), "var", m.Var, "other", old.D.Src().String()))
	}
	cfg.Maps[m.Var] = m
}

// Summary describes servers and locations for the UI.
type Summary struct {
	Servers []ServerSummary `json:"servers"`
	Maps    []MapSummary    `json:"maps"`
}

// ServerSummary describes a server block.
type ServerSummary struct {
	Index     int               `json:"index"`
	Names     []string          `json:"names"`
	Listens   []Listen          `json:"listens"`
	Src       *Src              `json:"src,omitempty"`
	Locations []LocationSummary `json:"locations"`
}

// LocationSummary describes a location block.
type LocationSummary struct {
	Label    string            `json:"label"`
	Src      *Src              `json:"src,omitempty"`
	Children []LocationSummary `json:"children,omitempty"`
}

// MapSummary describes a map block.
type MapSummary struct {
	Source string `json:"source"`
	Var    string `json:"var"`
	Src    *Src   `json:"src,omitempty"`
}

// Summary lists servers and their locations in config order.
func (cfg *Config) Summary() Summary {
	sum := Summary{Servers: []ServerSummary{}, Maps: []MapSummary{}}
	for _, s := range cfg.Servers {
		ss := ServerSummary{Index: s.Index, Names: s.Names, Listens: s.Listens, Src: s.D.Src()}
		ss.Locations = locSummaries(s.D.Block)
		sum.Servers = append(sum.Servers, ss)
	}
	for _, m := range cfg.Maps {
		sum.Maps = append(sum.Maps, MapSummary{Source: m.Source, Var: "$" + m.Var, Src: m.D.Src()})
	}
	for _, g := range cfg.Geos {
		sum.Maps = append(sum.Maps, MapSummary{Source: g.Source, Var: "$" + g.Var, Src: g.D.Src()})
	}
	slices.SortFunc(sum.Maps, func(a, b MapSummary) int { return strings.Compare(a.Var, b.Var) })
	return sum
}

func locSummaries(ds []*Directive) []LocationSummary {
	out := []LocationSummary{}
	for _, d := range ds {
		if d.Name != "location" || !d.HasBlock {
			continue
		}
		out = append(out, LocationSummary{Label: strings.Join(d.Args, " "), Src: d.Src(), Children: locSummaries(d.Block)})
	}
	return out
}
