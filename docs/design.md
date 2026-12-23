# Design: mdns

Companion to `plan.md`. This document records the protocol details and where
platform-specific code lives.

## Processes

- `mdnsd serve [flags]` — service mode (publisher). Hostname comes from
  `--host` or the sanitized local OS hostname; services come from repeated
  `--service <port>[:<type>[,...]]` flags.
  - Publishes mDNS records, participates in the sync channel, answers snapshot
    requests, probes configured TCP ports.
- `mdnsd consume [flags]` — consumer mode.
  - Joins the sync channel, listens to announcements, caches the registry **in
    memory only**. Never publishes and never answers snapshot requests.
- Interface/address narrowing: `--iface` picks explicit interfaces (virtual-name
  filtering is skipped for explicit names); `--ip` restricts published
  addresses and must be assigned to the selected interface(s). With only
  `--ip`, the owning interface(s) are chosen.
- `mdns-cli list|query|monitor|doctor` — stateless foreground client. Works
  without a local daemon and is never installed as a system service (only
  `mdnsd` is).
  - `query` first sends a standard mDNS query for each matched `<host>.local`
    (source port 5353, so answers are multicast and the system responder can
    refresh its cache), then performs a system lookup before printing;
    `--no-refresh` skips this. It never flushes global caches, edits hosts, or
    publishes records for a host.
  - `monitor` starts a passive sync-channel listener, takes an initial snapshot
    (sync-first, mDNS fallback), applies `announce`/`bye` events using the same
    merge rules, refreshes TTL on every announce (even equal `seq`), and
    reconciles with a periodic snapshot (default 30s) as a fallback. Entries
    expire after 90s without refresh. It redraws a human-readable table with an
    `UPDATED` column only when content changes; no JSON stream.

## mDNS records (port 5353, group 224.0.0.251)

| Type | Name | Data |
|---|---|---|
| A / AAAA | `<hostname>.local` | Published interface addresses |
| PTR | `_mdnsreg._udp.local` | `<hostname>._mdnsreg._udp.local` |
| SRV | `<hostname>._mdnsreg._udp.local` | `<hostname>.local`, sync port |
| TXT | `<hostname>._mdnsreg._udp.local` | `id=`, `os=`, `name=`, `domain=`, `ports=8080:o,3000:c` (legacy), `svc=8080:openai-compatible+http:o,3000::c`, `ver=` |

- Start performs RFC 6762-style probing (3 queries); a conflicting A record
  pointing at another IP causes the label to become `<name>-2`, `<name>-3`, ...
  When several interfaces are configured, the first interface probes once and
  every other interface publishes the same resolved hostname.
- Records use TTL 120s and are re-announced every 60s so OS resolver caches do
  not drop `<host>.local` while the daemon keeps running.
- Queries are answered multicast; queries from a non-5353 source port are
  answered unicast. Answers include only the related additional records
  (PTR → SRV/TXT → A/AAAA).

## Sync channel (port 5354, group 224.0.0.251, JSON)

Message `type` values:

- `announce{origin, seq, entries}`: on start/change a burst of 3, then every
  `--sync-interval` (default 30s). `removed` is reserved for origin removal.
- `snapshot_request{reply_addr}`: sent multicast by `mdns-cli` or a new node.
  Every service node replies unicast with its aggregated registry split into
  `snapshot{origin, entries, chunk, chunks}` packets bounded to ~1200 bytes.
  Consumer nodes never reply.
- `bye{origin}`: graceful shutdown; receivers drop entries of that origin.

Merge rule: key = hostname; higher `seq` wins; equal `seq` breaks ties by
origin. Entries expire after `3 × sync-interval` without refresh (minimum 6s);
a node's periodic announce refreshes the TTL of its local entry. Announce
entries must carry `origin` equal to the message origin, and snapshot replies
are only sent when `reply_addr` matches the source IP of the request.

## Services and port status

- TCP only. Ports are declared with `--service <port>[:<type>[,<type>...]]`;
  service types are lowercase tokens matching `[a-z0-9][a-z0-9._-]{0,31}`
  (recommended: `http`, `https`, `ssh`, `openai-compatible`, `video`, `rtsp`).
  A port may carry several types and shares one open/closed state.
- Entries carry `services` in sync JSON: `{port, types, state, checked_at}`.
  Mixed-version nodes may drop `services` when relaying snapshots; consumers
  treat a missing field as untyped services.
- `svc=` TXT encoding is `port:type+type:state` per item (comma separated);
  untyped services encode an empty type field (`22::o`). `ports=` is kept for
  older readers and carries the same states without types.
- Every `--port-check` (default 15s) the daemon dials `<published-ip>:<port>`
  for each published IP (`--ip` narrowing applies). Loopback addresses
  (127.0.0.0/8, ::1) are never probed, so a service bound only to 127.0.0.1
  reports `closed`.
- State changes bump `seq` and trigger an immediate announce and TXT update.

## Interface selection

1. Skip down, loopback, non-multicast, link-local-only, and virtual interfaces
   (name patterns in `internal/platform/platform.go` plus OS-specific patterns).
2. Prefer the interface holding the default route; otherwise the first eligible.
3. `--iface` overrides auto selection.
4. A multicast self-check runs on startup; interface/IP changes are rescanned
   every 30s and trigger re-publication.

## Per-OS code

| Concern | Linux | macOS | Windows |
|---|---|---|---|
| Interface filter extras / default route / hints | `internal/platform/iface_linux.go` | `iface_darwin.go` | `iface_windows.go` |
| Socket reuse + `IP_MULTICAST_IF` | `internal/netutil/net_unix.go` + `reuse_linux.go` | `net_unix.go` + `reuse_darwin.go` | `internal/netutil/net_windows.go` |
| Service install | `internal/service/service_linux.go` (systemd) | `service_darwin.go` (launchd) | `service_windows.go` (schtasks) |

macOS resolves `<host>.local` through Bonjour; Windows 10 1803+ through the DNS
Client (Private network profile; otherwise set `EnableMulticast=1`); Linux
through systemd-resolved (`MulticastDNS=yes`) or nss-mdns. `mdns-cli doctor`
prints the relevant hints.
