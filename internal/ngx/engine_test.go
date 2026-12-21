package ngx

import (
	"strconv"
	"strings"
	"testing"
)

func load(t *testing.T, files map[string]string) *Config {
	t.Helper()
	fs := NewFileSet()
	for p, c := range files {
		fs.Add(p, c)
	}
	cfg, err := Load(fs, "")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return cfg
}

func trace(t *testing.T, cfg *Config, url string, fsPaths ...string) *Result {
	t.Helper()
	return Trace(cfg, Request{URL: url, FS: FSOptions{Paths: fsPaths}})
}

const locConf = `
server {
    listen 80;
    server_name example.com;
    root /srv/www;

    location = / { return 200 "exact root"; }
    location / { return 200 "prefix root"; }
    location /images/ { return 200 "images"; }
    location ^~ /static/ { return 200 "static noregex"; }
    location ~* \.(gif|jpg)$ { return 200 "regex img $1"; }
    location /api/ {
        location /api/v2/ { return 200 "nested v2"; }
        location ~ \.json$ { return 200 "nested json"; }
        return 200 "api";
    }
}
`

func TestLocationSelection(t *testing.T) {
	cfg := load(t, map[string]string{"nginx.conf": locConf})
	cases := []struct{ url, body string }{
		{"http://example.com/", "exact root"},
		{"http://example.com/index.html", "prefix root"},
		{"http://example.com/images/a.png", "images"},
		{"http://example.com/images/a.JPG", "regex img JPG"},
		{"http://example.com/static/a.jpg", "static noregex"},
		{"http://example.com/api/x", "api"},
		{"http://example.com/api/v2/x", "nested v2"},
		{"http://example.com/api/x.json", "nested json"},
		{"http://example.com/api/v2/x.gif", "regex img gif"},
	}
	for _, c := range cases {
		res := trace(t, cfg, c.url)
		if res.Kind != "return" || res.Body != c.body {
			t.Errorf("%s: got kind=%s body=%q, want %q", c.url, res.Kind, res.Body, c.body)
		}
	}
}

func TestRegexNumberingPCRE(t *testing.T) {
	re, err := CompileRegex(`^/(?<a>x+)/(y+)/(?P<b>z+)$`, false)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := re.Exec("/xx/yy/zz")
	if m == nil || m.Groups[1] != "xx" || m.Groups[2] != "yy" || m.Groups[3] != "zz" || m.Named["b"] != "zz" {
		t.Fatalf("groups %#v", m)
	}
}

func TestServerSelection(t *testing.T) {
	cfg := load(t, map[string]string{"nginx.conf": `
http {
  server { listen 80; server_name first.test; return 200 first; }
  server { listen 80 default_server; server_name _; return 200 default; }
  server { listen 80; server_name *.example.com; return 200 wild-head; }
  server { listen 80; server_name www.example.*; return 200 wild-tail; }
  server { listen 80; server_name ~^(?<sub>\w+)\.regex\.test$; return 200 "regex $sub"; }
  server { listen 8080; server_name first.test; return 200 alt-port; }
}`})
	cases := []struct{ url, body string }{
		{"http://first.test/", "first"},
		{"http://unknown.test/", "default"},
		{"http://a.b.example.com/", "wild-head"},
		{"http://www.example.com/", "wild-head"}, // head wildcards win over tail ones
		{"http://www.example.org/", "wild-tail"},
		{"http://foo.regex.test/", "regex foo"},
		{"http://first.test:8080/", "alt-port"},
	}
	for _, c := range cases {
		res := trace(t, cfg, c.url)
		if res.Body != c.body {
			t.Errorf("%s: got %q (%s), want %q", c.url, res.Body, res.Kind, c.body)
		}
	}
	if res := trace(t, cfg, "http://first.test:9999/"); res.Kind != "no_server" {
		t.Errorf("no server: got %s", res.Kind)
	}
}

func TestRewriteFlags(t *testing.T) {
	cfg := load(t, map[string]string{"site.conf": `
location /old/ {
    rewrite ^/old/(.*)$ /new/$1 last;
}
location /new/ { return 200 "new $uri $args"; }
location /brk/ {
    rewrite ^/brk/(.*)$ /target/$1 break;
    proxy_pass http://backend/api/;
}
location /perm/ { rewrite ^ https://other.test$request_uri? permanent; }
location /redir/ { rewrite ^/redir/(.*) /x/$1 redirect; }
location /args/ { rewrite ^/args/(.*)$ /new/$1?a=1; }
location /noargs/ { rewrite ^/noargs/(.*)$ /new/$1?; }
location /loop/ { rewrite ^ /loop/ last; }
`})
	res := trace(t, cfg, "http://h/old/page?q=1")
	if res.Body != "new /new/page q=1" {
		t.Errorf("last: %q", res.Body)
	}
	res = trace(t, cfg, "http://h/brk/a/b?z=9")
	if res.Kind != "proxy" || res.Target != "http://backend/target/a/b?z=9" {
		t.Errorf("break+proxy: %s %q", res.Kind, res.Target)
	}
	res = trace(t, cfg, "http://h/perm/x?y=1")
	if res.Kind != "redirect" || res.Status != 301 || res.Target != "https://other.test/perm/x?y=1" {
		t.Errorf("permanent: %d %q", res.Status, res.Target)
	}
	res = trace(t, cfg, "http://h/redir/a")
	if res.Status != 302 || res.Target != "http://h/x/a" {
		t.Errorf("redirect: %d %q", res.Status, res.Target)
	}
	res = trace(t, cfg, "http://h/args/p?b=2")
	if res.Body != "new /new/p a=1&b=2" {
		t.Errorf("args append: %q", res.Body)
	}
	res = trace(t, cfg, "http://h/noargs/p?b=2")
	if res.Body != "new /new/p " {
		t.Errorf("args drop: %q", res.Body)
	}
	res = trace(t, cfg, "http://h/loop/")
	if res.Status != 500 {
		t.Errorf("loop: %d %s", res.Status, res.Kind)
	}
}

func TestProxyPassURI(t *testing.T) {
	cfg := load(t, map[string]string{"s.conf": `
upstream app { server 10.0.0.1:8080; server 10.0.0.2:8080; }
location /a/ { proxy_pass http://app/; }
location /b/ { proxy_pass http://app; }
location /c/ { proxy_pass http://app/x/y; }
location /d { proxy_pass http://app/z/; }
location ~ ^/e/ { proxy_pass http://app; }
location /f/ { set $up app; proxy_pass http://$up/fixed$uri; }
`})
	cases := []struct{ url, target string }{
		{"http://h/a/one/two?q=1", "http://app/one/two?q=1"},
		{"http://h/b/one//two?q=1", "http://app/b/one//two?q=1"}, // unparsed URI is passed as is
		{"http://h/c/one", "http://app/x/yone"},
		{"http://h/dx", "http://app/z/x"},
		{"http://h/e/k%20m?q", "http://app/e/k%20m?q"},
		{"http://h/f/k?q=1", "http://app/fixed/f/k"},
	}
	for _, c := range cases {
		res := trace(t, cfg, c.url)
		if res.Kind != "proxy" || res.Target != c.target {
			t.Errorf("%s: got %s %q, want %q", c.url, res.Kind, res.Target, c.target)
		}
	}
	res := trace(t, cfg, "http://h/a/x")
	if res.Upstream != "app" || len(res.UpstreamServers) != 2 {
		t.Errorf("upstream: %q %v", res.Upstream, res.UpstreamServers)
	}
	// auto redirect: /a -> /a/
	res = trace(t, cfg, "http://h/a?x=1")
	if res.Kind != "redirect" || res.Status != 301 || res.Target != "http://h/a/?x=1" {
		t.Errorf("auto redirect: %s %d %q", res.Kind, res.Status, res.Target)
	}
}

func TestTryFilesAndIndex(t *testing.T) {
	cfg := load(t, map[string]string{"s.conf": `
root /srv/app/public;
index index.php index.html;
location / { try_files $uri $uri/ /index.php?$query_string; }
location ~ \.php$ {
    fastcgi_pass unix:/run/php.sock;
    fastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;
}
location /assets/ { try_files $uri =404; }
error_page 404 /404.html;
location = /404.html { internal; }
`})
	res := trace(t, cfg, "http://h/users/5?x=1")
	if res.Kind != "fastcgi" || res.URI != "/index.php" || res.Args != "x=1" {
		t.Errorf("fallback: %s %q %q", res.Kind, res.URI, res.Args)
	}
	var script string
	for _, p := range res.Params {
		if p.Name == "SCRIPT_FILENAME" {
			script = p.Value
		}
	}
	if script != "/srv/app/public/index.php" {
		t.Errorf("SCRIPT_FILENAME %q", script)
	}
	res = trace(t, cfg, "http://h/robots.txt", "/srv/app/public/robots.txt")
	if res.Kind != "static" || res.Target != "/srv/app/public/robots.txt" {
		t.Errorf("static: %s %q", res.Kind, res.Target)
	}
	res = trace(t, cfg, "http://h/docs/", "/srv/app/public/docs/index.html")
	if res.Kind != "static" || res.URI != "/docs/index.html" {
		t.Errorf("index: %s %q", res.Kind, res.URI)
	}
	res = trace(t, cfg, "http://h/assets/missing.css", "/srv/app/public/404.html")
	if res.Kind != "static" || res.Status != 404 || res.URI != "/404.html" {
		t.Errorf("error_page: %s %d %q", res.Kind, res.Status, res.URI)
	}
	res = trace(t, cfg, "http://h/404.html", "/srv/app/public/404.html")
	if res.Status != 404 || res.Kind != "static" {
		t.Errorf("internal location: %s %d", res.Kind, res.Status)
	}
}

func TestMapAndIf(t *testing.T) {
	cfg := load(t, map[string]string{"nginx.conf": `
http {
  map $uri $backend {
    default        main;
    /exact         exact;
    ~^/v(?<ver>\d+)/  "v$ver";
  }
  map $http_x_env $envname { default prod; staging stage; }
  server {
    listen 80;
    location / {
      if ($request_method = POST) { return 405; }
      if ($http_x_env) { return 200 "env $envname $backend"; }
      return 200 "backend $backend";
    }
  }
}`})
	cases := []struct {
		url, method, hdr, body string
		status                 int
	}{
		{"http://h/exact", "GET", "", "backend exact", 200},
		{"http://h/v3/x", "GET", "", "backend v3", 200},
		{"http://h/other", "GET", "", "backend main", 200},
		{"http://h/other", "GET", "staging", "env stage main", 200},
		{"http://h/other", "POST", "", "", 405},
	}
	for _, c := range cases {
		req := Request{URL: c.url, Method: c.method}
		if c.hdr != "" {
			req.Headers = []Header{{Name: "X-Env", Value: c.hdr}}
		}
		res := Trace(cfg, req)
		if res.Body != c.body || res.Status != c.status {
			t.Errorf("%s %s: got %d %q, want %d %q", c.method, c.url, res.Status, res.Body, c.status, c.body)
		}
	}
}

func TestAccessAndAlias(t *testing.T) {
	cfg := load(t, map[string]string{"s.conf": `
location /admin/ { allow 10.0.0.0/8; deny all; proxy_pass http://admin; }
location /ret/ { deny all; return 200 ok; }
location /files/ { alias /data/shared/; }
location ~ ^/img/(.+)$ { alias /data/img/$1; }
`})
	if res := Trace(cfg, Request{URL: "http://h/admin/", RemoteAddr: "10.1.2.3"}); res.Kind != "proxy" {
		t.Errorf("allow: %s", res.Kind)
	}
	// return runs in the rewrite phase, before access checks
	if res := Trace(cfg, Request{URL: "http://h/ret/"}); res.Status != 200 || !hasNote(res.Notes, "return_before_access") {
		t.Errorf("return before deny: %d %+v", res.Status, res.Notes)
	}
	if res := Trace(cfg, Request{URL: "http://h/admin/", RemoteAddr: "192.168.1.1"}); res.Status != 403 {
		t.Errorf("deny: %d", res.Status)
	}
	res := Trace(cfg, Request{URL: "http://h/files/a/b.txt", FS: FSOptions{Mode: "all"}})
	if res.Target != "/data/shared/a/b.txt" {
		t.Errorf("alias: %q", res.Target)
	}
	res = Trace(cfg, Request{URL: "http://h/img/x/y.png", FS: FSOptions{Mode: "all"}})
	if res.Target != "/data/img/x/y.png" {
		t.Errorf("regex alias: %q", res.Target)
	}
}

func TestIncludesAndDump(t *testing.T) {
	dump := `nginx: the configuration file /etc/nginx/nginx.conf syntax is ok
# configuration file /etc/nginx/nginx.conf:
http {
    include /etc/nginx/conf.d/*.conf;
}

# configuration file /etc/nginx/conf.d/app.conf:
server { listen 80; location / { return 200 "from dump"; } }
`
	files, ok := SplitDump(dump)
	if !ok || len(files) != 2 {
		t.Fatalf("split: %v %d", ok, len(files))
	}
	fs := NewFileSet()
	for _, f := range files {
		fs.Add(f.Path, f.Content)
	}
	cfg, err := Load(fs, files[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if res := trace(t, cfg, "http://h/"); res.Body != "from dump" {
		t.Errorf("dump: %q", res.Body)
	}

	// An uploaded folder with absolute include paths.
	cfg = load(t, map[string]string{
		"nginx/nginx.conf":          "http { include /etc/nginx/sites-enabled/*; }",
		"nginx/sites-enabled/a.com": "server { listen 80; server_name a.com; return 200 a; }",
	})
	if res := trace(t, cfg, "http://a.com/"); res.Body != "a" {
		t.Errorf("mapped include: %q", res.Body)
	}
	if !hasNote(cfg.Notes, "include_mapped") {
		t.Errorf("expected include_mapped note, got %+v", cfg.Notes)
	}
}

func hasNote(ns []Note, code string) bool {
	for _, n := range ns {
		if n.Code == code {
			return true
		}
	}
	return false
}

func TestParseErrors(t *testing.T) {
	for _, src := range []string{"server {", "server { listen 80 }", "}", `location "/a { }`} {
		if _, err := Parse("x.conf", src, nil); err == nil {
			t.Errorf("%q: expected an error", src)
		}
	}
	ds, err := Parse("x.conf", `set $a "q\"uote"; # c
location ~ "^/a{2}$" { return 200 ${a}x; }
content_by_lua_block { ngx.say("}") }`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ds[0].Args[1] != `q"uote` || ds[1].Args[1] != "^/a{2}$" || ds[1].Block[0].Args[1] != "${a}x" || !strings.Contains(ds[2].Raw, "ngx.say") {
		t.Errorf("parsed %+v %+v", ds[0], ds[1])
	}
}

func TestNormalizeURI(t *testing.T) {
	cases := map[string]string{
		"/a//b":        "/a/b",
		"/a/./b/../c":  "/a/c",
		"/a/%2e%2e/b":  "/b",
		"/%7Euser/":    "/~user/",
		"/a/b/..":      "/a/",
		"/caf%C3%A9":   "/café",
		"/a%2Fb":       "/a/b",
		"/x/../../etc": "",
	}
	for in, want := range cases {
		got, err := normalizeURI(in, true)
		if want == "" {
			if err == nil {
				t.Errorf("%s: expected error, got %q", in, got)
			}
			continue
		}
		if got != want {
			t.Errorf("%s: got %q want %q", in, got, want)
		}
	}
}

// map keys may be the empty string ("" 1;), which a real config uses to
// catch an unset variable.
func TestMapEmptyKey(t *testing.T) {
	cfg := load(t, map[string]string{"nginx.conf": `
http {
  map $http_x_enc $enc {
    default  $http_x_enc;
    ""       none;
  }
  server { listen 80; location / { return 200 "enc=$enc"; } }
}`})
	if res := trace(t, cfg, "http://h/"); res.Body != "enc=none" {
		t.Fatalf("empty value: %q", res.Body)
	}
	res := Trace(cfg, Request{URL: "http://h/", Headers: []Header{{Name: "X-Enc", Value: "br"}}})
	if res.Body != "enc=br" {
		t.Fatalf("set value: %q", res.Body)
	}
}

// nginx lets ")" follow a quoted string: if ($v = 'no') { ... }
// (checked against nginx 1.31.7).
func TestIfQuotedBeforeParen(t *testing.T) {
	cfg := load(t, map[string]string{"nginx.conf": `
http {
  map $http_x_acc $acc { default yes; deny no; }
  server { listen 80;
    location / {
      if ($acc = 'no') { return 404; }
      if ($acc = "yes") { return 200 "ok"; }
      return 500;
    }
  }
}`})
	if res := trace(t, cfg, "http://h/"); res.Status != 200 || res.Body != "ok" {
		t.Fatalf("allowed: %d %q", res.Status, res.Body)
	}
	res := Trace(cfg, Request{URL: "http://h/", Headers: []Header{{Name: "X-Acc", Value: "deny"}}})
	if res.Status != 404 {
		t.Fatalf("denied: %d", res.Status)
	}
}

// Uploaded files exist on the virtual disk under /etc/nginx/, and a
// relative root is resolved against that prefix.
func TestUploadedFilesMounted(t *testing.T) {
	cfg := load(t, map[string]string{
		"conf/nginx.conf": `http { server { listen 80;
  root html/site;
  error_page 404 /404.html;
  location / { try_files $uri =404; }
  location = /path { return 200 "$document_root|$request_filename"; }
} }`,
		"conf/html/site/50x.html": "<p>down</p>",
		"conf/html/site/404.html": "<p>missing</p>",
	})
	res := trace(t, cfg, "http://h/50x.html")
	if res.Status != 200 || res.Target != "/etc/nginx/html/site/50x.html" {
		t.Fatalf("mounted page: %d %q %q", res.Status, res.Kind, res.Target)
	}
	res = trace(t, cfg, "http://h/nope.html")
	if res.Status != 404 || res.Target != "/etc/nginx/html/site/404.html" {
		t.Fatalf("error page: %d %q %q", res.Status, res.Kind, res.Target)
	}
	if res := trace(t, cfg, "http://h/path"); res.Body != "/etc/nginx/html/site|/etc/nginx/html/site/path" {
		t.Fatalf("vars: %q", res.Body)
	}
	if res := Trace(cfg, Request{URL: "http://h/50x.html", FS: FSOptions{Mode: "none"}}); res.Status != 404 {
		t.Fatalf("mode none: %d", res.Status)
	}
}

// A URL without a port reaches servers that listen only on 8080 (behind a
// balancer); an explicit port is kept.
func TestPortFallback(t *testing.T) {
	cfg := load(t, map[string]string{"nginx.conf": `http {
  server { listen 8080 default_server; server_name _; return 200 "default"; }
  server { listen 8080; server_name app.example.com; return 200 "app $server_port"; }
  server { listen 9000; server_name other.example.com; return 200 "other"; }
}`})
	cases := map[string]string{
		"http://app.example.com/":        "app 8080",
		"http://other.example.com/":      "other",
		"http://unknown.example.com/":    "default",
		"http://app.example.com:8080/x":  "app 8080",
		"http://other.example.com:8080/": "default",
	}
	for url, want := range cases {
		if res := trace(t, cfg, url); res.Body != want {
			t.Errorf("%s: %q, want %q", url, res.Body, want)
		}
	}
	if res := trace(t, cfg, "http://app.example.com:80/"); res.Kind != "no_server" {
		t.Errorf("explicit :80: kind %q", res.Kind)
	}
}

// $status in error_page handlers, recorded from nginx 1.31.7.
func TestStatusVariable(t *testing.T) {
	cfg := load(t, map[string]string{"nginx.conf": `http { server { listen 80;
  location /a { error_page 404 @e; return 404; }
  location /b { error_page 404 =410 @e; return 404; }
  location /c { error_page 404 = @e; return 404; }
  location /d { error_page 403 /page; return 403; }
  location = /page { return 200 "page s=[$status]"; }
  location /n { return 200 "normal s=[$status]"; }
  location @e { return 200 "named s=[$status]"; }
} }`})
	for url, want := range map[string]string{
		"/a": "404 named s=[404]", "/b": "410 named s=[410]", "/c": "200 named s=[200]",
		"/d": "403 page s=[403]", "/n": "200 normal s=[200]",
	} {
		res := trace(t, cfg, "http://h"+url)
		if got := strconv.Itoa(res.Status) + " " + res.Body; got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
	}
}

// A typed URL with a space or non-ASCII is encoded the way a browser sends
// it instead of being rejected.
func TestURLEncodedLikeBrowser(t *testing.T) {
	cfg := load(t, map[string]string{"nginx.conf": `http { server { listen 80;
  location /r/ { return 200 "uri=$uri args=$args ru=$request_uri"; }
} }`})
	res := trace(t, cfg, "http://h/r/report name/ü?q=a b&s='x'\t")
	want := "uri=/r/report name/ü args=q=a%20b&s=%27x%27 ru=/r/report%20name/%C3%BC?q=a%20b&s=%27x%27"
	if res.Status != 200 || res.Body != want {
		t.Fatalf("got %d %q\nwant %q", res.Status, res.Body, want)
	}
	encoded := false
	for _, s := range res.Steps {
		if s.Code == "url_encoded" {
			encoded = true
		}
	}
	if !encoded {
		t.Fatal("no url_encoded step")
	}
	for in, out := range map[string]string{
		"/a b":       "/a%20b",
		"/{x}?{y}":   "/%7Bx%7D?{y}",
		"/ok?a=1&b=": "/ok?a=1&b=",
		"/q?'":       "/q?%27",
		"/p'?x":      "/p'?x",
	} {
		if got, _ := browserEncode(in); got != out {
			t.Errorf("browserEncode(%q) = %q, want %q", in, got, out)
		}
	}
}

// proxy_pass with $uri sends a decoded space raw; real nginx 1.31.7 sent
// "GET /dispatch/a b/ HTTP/1.1" and the upstream answered 400.
func TestProxyRawSpaceWarning(t *testing.T) {
	cfg := load(t, map[string]string{"nginx.conf": `http { server { listen 80;
  location /x/ { set $d dispatch; proxy_pass http://127.0.0.1:81/$d$uri$is_args$args; }
  location /y/ { proxy_pass http://127.0.0.1:81; }
} }`})
	res := trace(t, cfg, "http://h/x/a%20b/")
	if res.Target != "http://127.0.0.1:81/dispatch/x/a b/" || !hasNote(res.Notes, "proxy_uri_raw") {
		t.Fatalf("x: %q %+v", res.Target, res.Notes)
	}
	res = trace(t, cfg, "http://h/y/a%20b/")
	if res.Target != "http://127.0.0.1:81/y/a%20b/" || hasNote(res.Notes, "proxy_uri_raw") {
		t.Fatalf("y: %q %+v", res.Target, res.Notes)
	}
}
