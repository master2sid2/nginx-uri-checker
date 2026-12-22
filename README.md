# nginx URI checker

[![CI](https://github.com/master2sid2/nginx-uri-checker/actions/workflows/ci.yml/badge.svg)](https://github.com/master2sid2/nginx-uri-checker/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/master2sid2/nginx-uri-checker)](https://github.com/master2sid2/nginx-uri-checker/releases)
[![Go](https://img.shields.io/github/go-mod/go-version/master2sid2/nginx-uri-checker)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A web app that explains how nginx handles a request with your configuration.
Load a whole config directory (includes are resolved), an archive, the output
of `nginx -T` or just a few `location` blocks, type a URL, and get the result
with every decision step by step, each step linked to the line of the config
that made it.

**Try it online: [nginx-uri.my-work.pp.ua](https://nginx-uri.my-work.pp.ua)**
(the latest release, no sign-up). Your configuration stays in your browser;
the server keeps a copy in memory only, and htpasswd passwords and private
keys are stripped before upload. To check configs that must not leave your
network, run your own copy: see [Quick start](#quick-start).

Typical questions it answers: *which `server` and `location` get this URL?*,
*where does this `rewrite` chain end?*, *what URI does the upstream see after
`proxy_pass`?*, *which file does `try_files` serve?*, *why is this a 403?*

## Features

- Upload a folder (drag and drop keeps the directory structure), a `.zip` /
  `.tar.gz` / `.tar` archive, paste `nginx -T` output or a single snippet;
  `include` globs are resolved.
- Step-by-step trace with the source line of every decision highlighted, the
  final result (status, redirect, file, upstream URI, FastCGI params, response
  headers) and a history of traces.
- Batch mode: trace a list of URLs at once.
- Edit files in the browser and trace again.
- Two layouts (trace in a column on the right, or below the code) with
  draggable pane sizes kept in the browser.
- The workspace lives in the browser (IndexedDB), the server only caches it
  in memory; no accounts, no database, nothing written to disk.
- Passwords from htpasswd files and private keys are stripped in the browser
  before uploading (with a warning).
- Single static binary with an embedded UI, or a small distroless Docker
  image (linux/amd64, linux/arm64).
- English and Russian interface.

## What is emulated

The app does not run nginx. It emulates nginx's request processing in Go:

- server selection: `listen` port, `server_name` exact / leading wildcard /
  trailing wildcard / regex, `default_server`;
- URI normalization: `%XX` decoding, `.`/`..`, `merge_slashes`;
- location search exactly as `ngx_http_core_find_location` does it: `=`,
  longest prefix, `^~`, regexes in order, nested locations, named locations,
  the auto redirect for `location /dir/ { proxy_pass ...; }`, `internal`;
- the rewrite module: `rewrite` with `last` / `break` / `redirect` /
  `permanent` and argument handling, `return`, `set`, `if` (all operators,
  `-f`/`-d`/`-e`), `break`, the 10-cycle limit, captures `$1..$9` and named
  captures, and the "if is evil" config switch;
- `map` (exact, `hostnames` wildcards, regexes with captures, `default`,
  `volatile`), including nginx's quirk that a regex map evaluated inside a
  string overwrites `$1` for the whole string;
- `geo` (networks, single addresses, `ranges`, `delete`, `default`, a source
  variable, `proxy` / `proxy_recursive` with `X-Forwarded-For`): set the
  client address in the request options;
- `real_ip` (`set_real_ip_from`, `real_ip_header`, `real_ip_recursive`):
  set the balancer's address as the client and the header, or just the
  client's own address;
- access: `allow`/`deny`, `limit_except`, `auth_basic`;
- `try_files`, `index`, `root`/`alias`, `error_page` (with `=code`, named
  locations and URLs), internal redirects;
- content handlers: the exact upstream URI of `proxy_pass` (prefix
  replacement, unparsed URI, variables, `rewrite ... break`), `fastcgi_pass`
  with `fastcgi_split_path_info` and every `fastcgi_param` expanded,
  `uwsgi_pass`, `grpc_pass`, upstream blocks, `add_header` inheritance.

What exists on disk (for `try_files`, `index`, `if -f`, static files) is set
in the **Disk** tab: a list of paths, or "every file exists". The uploaded
files exist too: the folder of the main file is mounted as `/etc/nginx/`,
and relative `root` / `alias` paths are resolved against it, as in packaged
nginx builds. So `root html/site;` finds the pages you uploaded with the
config.

A URL without a port goes to port 80 (443 for https). When no server
listens there, which is usual for a config behind a balancer, the request
goes to the port where the host's `server_name` listens, and the trace says
so. A port written in the URL is always used as is.

## Limitations

Not emulated: Lua/njs/perl content, `auth_request` subrequests (assumed to
allow), `split_clients` (empty), real upstream responses.

The behaviour is checked against a real nginx: `internal/ngx/testdata/parity*`
and `testdata/geo.*` hold answers recorded from nginx 1.31.7 for ~120
tricky requests, and
`TestParityWithRealNginx` requires the emulator to give the same answers.

## Sessions

There are no accounts. Every browser gets its own workspace: the uploaded
configuration, disk settings and trace history. The browser keeps it in
IndexedDB (and the session id in localStorage), so it survives closing the
browser; tabs of one browser share it and follow each other's changes.

The server keeps a copy only in memory, to emulate requests. It forgets a
session after `-session-ttl` idle (2 h by default), on restart, or when it
needs room (`-max-sessions`, `-max-memory-mb`: the least recently used
session goes first). The browser then starts a new session and sends its copy
again, so nothing is lost. **Reset session** deletes the workspace from the
browser and from the server.

Before uploading, the browser reads the files (archives too) and looks for
htpasswd files with entries and private keys. It lists them and, if you
continue, uploads only their names: `auth_basic` only needs the file to exist,
and key files are never read. Other secrets inside `.conf` files are uploaded
as they are.

With `-intro` the page shows a short about/privacy dialog on the first visit;
the ⓘ button in the header shows it at any time.

## Quick start

### Docker

```sh
docker run --rm -p 8095:8095 ghcr.io/master2sid2/nginx-uri-checker:latest
```

Open http://localhost:8095. Images are published for every release as
`ghcr.io/master2sid2/nginx-uri-checker:vX.Y.Z` and `:latest`. A Compose
example is in [`deploy/docker-compose.yml`](deploy/docker-compose.yml).

### Binary

Download the binary for your platform from the
[releases page](https://github.com/master2sid2/nginx-uri-checker/releases),
check it against `SHA256SUMS`, make it executable and run it:

```sh
chmod +x nginx-uri-checker-v*-linux-amd64
./nginx-uri-checker-v*-linux-amd64          # http://localhost:8095
```

Or install it with Go 1.26+:

```sh
go install github.com/master2sid2/nginx-uri-checker/cmd/nginx-uri-checker@latest
```

### From source

```sh
make build
./bin/nginx-uri-checker            # http://localhost:8095
make docker                        # local image, see IMAGE in the Makefile
```

Then click **Load the example**, or drop your `/etc/nginx` folder or an
archive of it on the page. Paths like `include /etc/nginx/conf.d/*.conf;` are
found in an uploaded folder even when its root is not `/etc/nginx`.

The server keeps uploaded configurations only in memory, but they still reach
it: run your own instance for configurations you would not paste into a
third-party site. Set `-trust-proxy` only behind a reverse proxy that sets
`X-Forwarded-For`.

For a public instance, run it behind a TLS reverse proxy with `-trust-proxy`,
`-trusted-proxies <proxy IPs>`, `-rate-limit 20` and `-intro`, and keep the
log level at `info`: the access log has no query strings for `/api/` and the
app log has no URLs or file contents.

## Configuration

Every flag has an environment variable; precedence is flag > env > default.

| Flag | Env | Default | |
|---|---|---|---|
| `-listen` | `NGINX_URI_CHECKER_LISTEN` | `:8095` | listen address |
| `-session-ttl` | `NGINX_URI_CHECKER_SESSION_TTL` | `2h` | idle lifetime of a session on the server |
| `-max-sessions` | `NGINX_URI_CHECKER_MAX_SESSIONS` | `500` | sessions in memory; the least recently used one makes room |
| `-max-memory-mb` | `NGINX_URI_CHECKER_MAX_MEMORY_MB` | `1024` | config MiB over all sessions (raw text; parsed configs take a few times more) |
| `-max-upload-mb` | `NGINX_URI_CHECKER_MAX_UPLOAD_MB` | `32` | one upload request |
| `-max-files` | `NGINX_URI_CHECKER_MAX_FILES` | `3000` | config files per session |
| `-max-config-mb` | `NGINX_URI_CHECKER_MAX_CONFIG_MB` | `64` | config bytes per session |
| `-trust-proxy` | `NGINX_URI_CHECKER_TRUST_PROXY` | `false` | client IP from `X-Forwarded-For` (walked from the right) / `X-Real-IP` |
| `-trusted-proxies` | `NGINX_URI_CHECKER_TRUSTED_PROXIES` | | proxy IPs/CIDRs: only these peers are trusted, and they are skipped in `X-Forwarded-For` |
| `-rate-limit` | `NGINX_URI_CHECKER_RATE_LIMIT` | `0` | API requests per second per client IP (burst 3×, at least 10); new sessions 10 a minute; `0` = off |
| `-intro` | `NGINX_URI_CHECKER_INTRO` | `false` | about/privacy dialog on the first visit |
| `-static-dir` | `NGINX_URI_CHECKER_STATIC_DIR` | | serve the UI from disk (development) |
| `-log-file` | `NGINX_URI_CHECKER_LOG_FILE` | `stderr` | `stdout`, `stderr`, `off` or a path |
| `-log-level` | `NGINX_URI_CHECKER_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `-log-format` | `NGINX_URI_CHECKER_LOG_FORMAT` | `text` | `text` or `json` |
| `-access-log` | `NGINX_URI_CHECKER_ACCESS_LOG` | `stdout` | `stdout`, `stderr`, `off` or a path |
| `-access-log-format` | `NGINX_URI_CHECKER_ACCESS_LOG_FORMAT` | `text` | `text` or `json` |

Subcommands: `serve` (default), `healthcheck` (for the Docker `HEALTHCHECK`),
`version`. `SIGHUP` reopens log files.

## API

The UI uses a small JSON API; every call except `POST /api/session` and the
health checks needs the `X-Session-ID` header returned by `POST /api/session`.

| Endpoint | Body / parameters |
|---|---|
| `POST /api/session`, `GET /api/session`, `DELETE /api/session` | start / inspect / reset a session |
| `GET /api/workspace`, `PUT /api/workspace` | the whole session as JSON (`files`, `entry`, `fs`, `history`): the browser stores it and restores a lost session with it |
| `POST /api/config/upload[?merge=1]` | multipart `files`: config files (name = relative path) or `.zip` / `.tar.gz` / `.tar` |
| `POST /api/config/text` | `{"text": "...", "name": "x.conf", "merge": false}`; `nginx -T` output is split into its files |
| `POST /api/config/example` | load the demo configuration |
| `GET /api/config`, `DELETE /api/config` | files, main file, warnings, servers and locations / clear |
| `GET /api/config/file?path=`, `PUT /api/config/file`, `DELETE /api/config/file?path=` | read / write (`{"path", "content"}`) / delete one file |
| `PUT /api/config/entry` | `{"entry": "/etc/nginx/nginx.conf"}`: the main file |
| `GET /api/fs`, `PUT /api/fs` | `{"mode": "list"\|"all"\|"none", "paths": [...]}`: what exists on disk |
| `POST /api/trace` | `{"url", "method", "headers": [{"name","value"}], "remote_addr"}` |
| `POST /api/trace/batch` | `{"urls": [...]}` |
| `GET /api/history`, `DELETE /api/history` | trace history |
| `GET /healthz` | liveness, no session needed |

Example:

```sh
sid=$(curl -s -X POST localhost:8095/api/session | jq -r .id)
curl -s -H "X-Session-ID: $sid" -H 'Content-Type: application/json' \
  -d '{"text": "server { listen 80; location /api/ { proxy_pass http://backend/v1/; } }"}' \
  localhost:8095/api/config/text >/dev/null
curl -s -H "X-Session-ID: $sid" -H 'Content-Type: application/json' \
  -d '{"url": "http://example.com/api/users?id=1"}' localhost:8095/api/trace | jq -c '.result | {kind, target}'
# {"kind":"proxy","target":"http://backend/v1/users?id=1"}
```

The full result also has the matched `server` and `location`, every step with
its source line, variables, request headers sent upstream and notes.

## Development

```sh
make dev     # UI from web/static, no rebuild for UI edits
make test    # includes the parity tests and the i18n / English-only checks
make lint
make race    # tests with the race detector
```

All code and comments are English; interface texts live in
`internal/i18n/locales/<lang>/*.json` (English and Russian).

Releases: add a `## [vX.Y.Z] - YYYY-MM-DD` section to `CHANGELOG.md`, then
push a `vX.Y.Z` tag. The release workflow builds the binaries with
GoReleaser (release notes come from that CHANGELOG section) and pushes a
multi-arch image to `ghcr.io/master2sid2/nginx-uri-checker`.

## License

[MIT](LICENSE)
