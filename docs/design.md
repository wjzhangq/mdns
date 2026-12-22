# Design: mdns

Companion to `plan.md`. This document records the protocol details and where
platform-specific code lives.

## Processes

- `mdnsd <hostname> [port1,port2,...] [flags]` — service mode (publisher).
  - Publishes mDNS records, participates in the sync channel, answers snapshot
    requests, probes configured TCP ports.
- `mdnsd [flags]` — consumer mode (no hostname).
  - Joins the sync channel, listens to announcements, caches the registry **in
    memory only**. Never publishes and never answers snapshot requests.
- `mdns-cli list|query|doctor` — stateless client. Works without a local daemon.

## mDNS records (port 5353, group 224.0.0.251)

| Type | Name | Data |
|---|---|---|
| A / AAAA | `<hostname>.local` | Published interface addresses |
| PTR | `_mdnsreg._udp.local` | `<hostname>._mdnsreg._udp.local` |
| SRV | `<hostname>._mdnsreg._udp.local` | `<hostname>.local`, sync port |
| TXT | `<hostname>._mdnsreg._udp.local` | `id=`, `os=`, `name=`, `domain=`, `ports=8080:o,3000:c`, `ver=` |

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

## Port status

- TCP only. Positional arguments after hostname are ports (`8080,3000`).
- Every `--port-check` (default 15s) the daemon dials `<external-ip>:<port>`
  for each published interface IP. Loopback addresses (127.0.0.0/8, ::1) are
  never probed, so a service bound only to 127.0.0.1 reports `closed`.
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
