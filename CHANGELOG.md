# Changelog

All notable changes to this project are documented here. Versions follow
[semantic versioning](https://semver.org).

## [Unreleased]

## [v0.2.1] - 2026-12-22

### Added

- Layout switch in the header: three columns, or files and code on top with
  the trace below (the phone layout, now also on a desktop). The choice is
  kept in the browser; both layouts have draggable pane sizes (side width,
  and the trace width or height), saved separately.
- The app version is shown in the header and in the about dialog.

## [v0.2.0] - 2026-12-22

### Added

- The workspace is kept in the browser (IndexedDB, session id in
  localStorage): it survives closing the browser, tabs share it, and a
  session the server has forgotten is restored from the browser copy.
  New `GET/PUT /api/workspace`.
- Htpasswd files with entries and private keys are found in the browser
  (archives are read there too) and uploaded without their contents after a
  warning.
- App-styled dialogs replace the browser's `confirm()`.
- `-intro`: an about/privacy dialog on the first visit, also behind the ⓘ
  button.
- `-rate-limit` (per client IP, stricter for new sessions),
  `-trusted-proxies`, `-max-memory-mb`.

### Changed

- A full store evicts the least recently used session instead of refusing
  new ones with 429.
- The client IP is taken from the right end of `X-Forwarded-For`, skipping
  trusted proxies, so a client cannot spoof it.
- The access log drops query strings of `/api/` requests (they carry config
  file names); the debug log no longer has the traced URL.

## [v0.1.0] - 2026-12-21

First public release.

### Added

- nginx request emulator: server and location selection, URI normalization,
  the rewrite module (`rewrite`, `return`, `set`, `if`, `break`), `map`,
  `try_files`, `index`, `root` / `alias`, `error_page`, access rules
  (`allow` / `deny`, `limit_except`, `auth_basic`), the exact upstream URI of
  `proxy_pass`, `fastcgi_pass` with every `fastcgi_param` expanded,
  `uwsgi_pass`, `grpc_pass`, upstream blocks and `add_header` inheritance.
- `geo` blocks and the realip module.
- Parity tests: answers recorded from a real nginx 1.31.7 for ~120 tricky
  requests; the emulator must give the same answers.
- Web UI with a step-by-step explanation and source highlighting, batch
  traces and trace history; English and Russian interface.
- Temporary in-memory sessions, uploads of folders and archives
  (`.zip`, `.tar.gz`, `.tar`), `nginx -T` paste, file editing in the browser.
- Uploaded files are mounted as `/etc/nginx/`; relative `root` / `alias`
  are resolved against it.
- A URL without a port reaches servers that listen only on another port
  (configs behind a balancer); the trace explains it.
- `$status` follows nginx in `error_page` handlers and `return`.
- Release binaries for Linux and macOS (amd64, arm64) and a multi-arch Docker
  image `ghcr.io/master2sid2/nginx-uri-checker` (linux/amd64, linux/arm64).

### Fixed

- A dropped folder lost its directory structure (Go's multipart `FileName`
  keeps only the base name); the path is now sent separately.
- `""` map keys and `)` right after a quoted string (`if ($a = 'x')`) were
  parse errors.
