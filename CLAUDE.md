# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

MikroTik Rule Toggle — remote control panel for MikroTik firewall rules and kid-control. Go web server (API + PWA UI) with toggles, timers, groups, presets, audit log. RouterOS 7 script syncs state by comment/name tags (`hook:<name>`).

Params have a `kind`: `device` (kid-control, inverted logic) or `service` (firewall/DNS block). Services can belong to a `group` (games/video/social + custom); groups get a master toggle and group timers in the UI. Presets apply batch actions (block groups / release with timer). All grouping is server-side only — the router receives a flat params-only JSON.

## Build & Run

```bash
# Build
go build -o hook-server ./server/

# Run locally
AUTH_TOKEN=test ./hook-server

# Docker via Make (pulls pre-built image from ghcr.io)
make up

# Docker manually
HOST_IP=10.0.0.5 docker compose up -d

# Local build (without CI)
make build-local

# Update on server (pull new image + restart)
make restart

# Test API
curl -H "Authorization: Bearer test" http://localhost:8080/api/state

# Tests
go test ./server/
```

## Architecture

- `server/main.go` — `app` struct (store/audit/heartbeat) + routes, heartbeat (`RouterReport`), deployable script version check, graceful shutdown (SIGINT/SIGTERM → Shutdown → audit Flush)
- `server/handlers.go` — HTTP handlers as `app` methods, auth + body-limit middleware, name validation, router header parsing; router (by User-Agent) gets a name→enabled-only `/api/state` response
- `server/kidschedule.go` — `X-Kid-Schedule` parser
- `server/state.go` — `Store` (RWMutex + JSON file): params with kind/group, groups, presets, timers with `revert_enabled`, group fan-out ops, `PauseDevices`/`ResumeDevices`, `ApplyPreset`, v1→v2 migration (`migrate()`)
- `server/state_test.go` — migration, group toggle/timer, timer revert direction, pause/resume, presets
- `server/handlers_test.go`, `kidschedule_test.go`, `rsc_test.go` — router view, header parsing, validation, races (`go test -race`), .rsc invariants
- `server/templates.go` — service blocking template catalog (domains + CIDR ranges per service, grouped) + idempotent RouterOS import script generator (`/mikrotik/templates.rsc`); app-side import goes through `AddParam` (state-preserving)
- `server/audit.go` — `AuditLog` with buffered writes (5s flush), RWMutex, graceful Flush(), daily analytics
- `server/static/index.html` — single-page vanilla JS PWA, pull-to-refresh, countdown timers, bar charts
- `server/static/manifest.json` + `sw.js` — PWA support
- `server/static/icon.svg` — MikroTik logo (Simple Icons), used as favicon
- `server/static/icon-192.svg` — MikroTik logo on blue background, used as PWA/apple-touch-icon
- `mikrotik/remote-hook.rsc` — RouterOS 7 script, in-memory fetch, conntrack clearing, temp-block, auto-update, sends `X-Script-Version` header

- `entrypoint.sh` — replaces `your-server` and `token` placeholders in .rsc with `HOST_IP` and `AUTH_TOKEN` env at container startup
- `Dockerfile` — multi-stage build (golang → alpine)
- `.github/workflows/build.yml` — CI: `go vet` + `go test -race`, then builds Docker image and pushes to ghcr.io on push to master
- `Makefile` — `make up/down/logs/pull/restart/build-local`, auto-detects host IP via `ip route` (Linux) or `ipconfig` (macOS)

Single `main` package, no internal packages. Static files embedded via `//go:embed`. MikroTik scripts served from disk (`/mikrotik/` in container, copied via Dockerfile).

## MikroTik Script Conventions

- Firewall rules: matched by `comment` containing `hook:<param-name>`
- Kid-control: matched by `name` containing `hook:<param-name>` (inverted logic)
- `invertedSections` array controls which sections have inverted logic
- Scans configurable `sections` array (firewall filter/nat/mangle, kid-control, dns/static)
- Domain blocking: one `hook:<name>` toggles a pair — `/ip/dns/static` entry (`type=NXDOMAIN match-subdomain=yes`) + firewall filter rule with `dst-address-list` holding FQDN entries (RouterOS resolves FQDNs in address-lists dynamically). Script only flushes DNS cache on dns/static toggle; conntrack/temp-block is handled by the regular firewall flow
- Uses `:parse` to dynamically build commands — intentional due to RouterOS limitations
- JSON parsing via string search (`:find`) — RouterOS has no JSON parser
- Conntrack clearing: resolves address-lists to IPs via `/ip/firewall/address-list`, exact match for IPs, regex for CIDR
- Temp-block: collects src IPs (from src-address-list, src-address, or conntrack scan), adds to `_temp-block` with 30s TTL, kills all connections. Drop rule auto-created before established/related accept
- Pre-collection: src IPs gathered BEFORE rule enable (connections may disappear after drop activates)
- Fetch: `output=user as-value` (in-memory, no disk writes), `duration=10` (10s timeout)
- Fail-safe: any fetch/parse error → script aborts, no rules changed
- `scriptVersion` variable — increment on every .rsc change (server compares with router's `X-Script-Version` header)
- `http-header-field` treats COMMA as the header separator — a header value must never contain one. A comma-joined X-Seen-Params value bricked every fetch in v21/v22 (first run after install worked, every later run failed instantly with no packets sent; recovery = `/system/script/environment remove remoteHookSeen` + reinstall). Tags are ";"-joined; the script drops the global if it contains a comma or is >400 chars
- Avoid `&&`/`||` with possibly-unset globals — RouterOS does not short-circuit; nested `:if` only, like the `remoteHookLock` check
- Auto-update applies a downloaded script only if it contains the `# remote-hook EOF` end marker (truncation guard); keep that comment as the literal last line
- Template auto-import: server sends `templates_hash` (fingerprint of templates.rsc rendered for app-imported services) in the router response; script keeps the last applied hash in a global and on mismatch fetches `/mikrotik/templates.rsc?imported=1` + `/import`s it (idempotent). Global is wiped on reboot → one harmless re-import
- Template rules are kid-scoped: drop rules carry `src-address-list=kids-devices`; the script syncs that list every cycle from kid-control devices bound to `hook:*` users (MAC → DHCP lease → IP), marking its entries `kc:auto` (manual entries untouched)
- Template DNS layer is a SENSOR, not a blocker: always-on `dns/static type=FWD match-subdomain=yes address-list=blocked-<id>` harvesters (tag `tpl:<id>`, ROS ≥ 7.8) feed every resolved subdomain IP into the lists while answering normally — covers rotating CDN subdomains apex-FQDN resolution misses. NEVER tag harvesters `hook:` (the toggle cycle would flip them) and NEVER generate NXDOMAIN — it is LAN-wide and poisons the router's own FQDN resolution; the generated script removes legacy NXDOMAIN entries and adds missing kids scope (migration)
- SNI enforcement: per-domain `tls-host=*<domain>` tcp/443 drop rules share the service's `hook:<id>` tag (toggle together with the main rule); a permanent `tpl:quic-block` rule drops udp/443 for kids so browsers fall back to TCP TLS where SNI is visible. Because several filter rules share one hook tag, existence guards in the generated script must be SPECIFIC (`&& dst-address-list=...` / `&& tls-host=...`), never just the comment
- Kid schedule report: script reads `/ip/kid-control` users tagged `hook:*` every cycle and sends `X-Kid-Schedule: <param>/<flags>/<mon>/…/<sun>` (users `;`-joined, flags d/p, day = `start-end` minutes `+`-joined incl. `tur-*`, `""` = no access, `?` = unparseable, `-` = no users; unsafe names skipped, users past a 600-char cap left out). Server parses it (`kidschedule.go`) into `/api/heartbeat` `kid_schedule`; UI renders today's windows + 24h bar + next change on device cards (browser clock = router TZ assumed)
- Router clock: script sends `X-Router-Clock: <date>/<H>/<M>` (date as RouterOS prints it, `2026-12-15` or `dec/15/2026`; no colons); server derives the weekday (`parseRouterClock`) and `/api/heartbeat` returns `router_clock {dow (mon=0), min}` advanced to "now"; UI schedule uses it and falls back to the browser clock when absent
- "-" header value = "router checked, nothing found" (server clears stale data); an absent header = not reported (old script / first run) and keeps the previous value
- Param names / group ids are validated server-side (`^[A-Za-z0-9_.-]{1,64}$`, reserved: params/enabled/templates_hash/script_update/_temp-block); the router gets ONLY `{"name":{"enabled":bool}}` — the `.rsc` substring lookup must never see descriptions/groups
- Auto-update safety: the server never signals `script_update` if the served script still has the `your-server` placeholder or AUTH_TOKEN has RouterOS-unsafe chars; the script also refuses a download containing the placeholder. `server/rsc_test.go` checks .rsc invariants (EOF marker last line, every http-header-field part is a header) — CI runs it before pushing the image
- Rule inventory: script collects all `hook:` tags found during the scan and reports them NEXT cycle via `X-Seen-Params` header; server exposes them in `/api/heartbeat` (`seen_params`), UI flags params missing on the router

## Key Design Decisions

- State stored as JSON file (`data/state.json`), audit log in `data/audit.json` (max 2000 entries, buffered 5s); writes are atomic (temp + rename), a corrupt file is moved to `.bak` instead of crashing
- Timer pointers in `Param` are never mutated in place (snapshots from `GetState` share them) — use `setPendingTimer`/`clearTimer` or allocate new values
- Auth: optional Bearer token via `AUTH_TOKEN` env; applies only to `/api/*` routes
- UI stores token in localStorage
- Timer: `TempRelease` creates pending timer (`timer_duration`); countdown starts only after router fetches state (`disabled_until`). Active timers can be extended. `revert_enabled` stores the state to restore on expiry — timers work in both directions (release AND restrict, e.g. device pause)
- Device params (kid-control, `kind: device`): `enabled=true` in API → `disabled=yes` on MikroTik (enabled = unrestricted). UI toggle: checked = rule active on router (`toggleCard` inverts for devices); devices style it blue ("kid-control on" = schedule mode, NOT a hard block — during allowed hours the kid has access), services red (blocked)
- Groups/presets live in `state.json`; seeded on first run (games/video/social, homework/free-hour). Group titles/preset titles empty by default — UI translates well-known ids via i18n, custom ones store explicit `title`
- Legacy params (`inverted` without `kind`) are migrated on load; `inverted` is kept in sync for rollback compatibility
- Docker image built by GitHub Actions, pushed to `ghcr.io/mogilevich/mikrotik-rule-toggle`
- `docker compose` uses pre-built image; `make build-local` for local builds
- Graceful shutdown: SIGINT/SIGTERM → flush audit → stop server
