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
  - Keeps this host's system mDNS cache warm (`internal/refresh`): new or
    changed hosts are queried immediately, every host is re-queried every 60s,
    at most 32 hosts per 1s tick. Questions are batched A/AAAA queries
    (~1200-byte packets) sent from source port 5353, so answers come back
    multicast and the OS responder caches them; each host is also looked up
    through the OS resolver. Only new/changed results are logged.
  - `--proxy-publish` (requires `--peer`): see "Cross-subnet".
- Both modes serve a read-only status line on TCP `127.0.0.1:<sync-port>`
  (`internal/status`): `{mode, hostname, pid, started_at, hosts, conflicts,
  peers, proxied, docker_dns}`. `mdnsd service status` and `mdns-cli doctor` read it.
- `mdnsd service install|uninstall|status|restart|logs` manages the OS
  service (systemd / launchd LaunchAgent / scheduled task). Logs: journald,
  `~/Library/Logs/mdnsd.log`, `%ProgramData%\mdnsd\mdnsd.log`; `--log-file`
  mirrors stderr to a file rotated to `.1` above 10MB.
- The node ID (`origin`) is read from `--state-dir`, else `$STATE_DIRECTORY`
  (systemd `StateDirectory=mdnsd`), else the user config directory, else
  `/var/lib/mdnsd` for root on Linux. A node that cannot store it logs a warning.
- The Windows task is registered from XML: no execution time limit, no battery
  restrictions, and a one-minute repeating trigger that restarts a dead process
  (ignored while it is running).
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
    expire after their own `ttl_ms` (90s when absent) without refresh. It redraws a human-readable table with an
    `UPDATED` column only when content changes; no JSON stream. Update lines
    describe the change (`restarted`, `ips a->b`, `8080 closed->open`,
    `conflict duplicate-hostname`, ...).
  - `list` checks which published IPs this host can reach: up to 2 open
    service ports per IP are dialed (300ms per dial, 2s total, 32 workers);
    IPs are reordered reachable-first and marked `*` (reachable) / `?` (no open
    port to dial, or not finished within the budget). `--open` additionally
    drops hosts whose every IP was dialed and failed; `--no-verify` skips the
    check.
  - `--peer host[:port]` also sends unicast snapshot requests to sync nodes on
    other subnets (see "Cross-subnet").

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
- A query for a type the hostname does not have, such as AAAA, is answered with
  an NSEC record listing only A, so resolvers that ask for both do not wait.
- TXT strings hold 255 bytes. Longer `svc=` and `ports=` lists continue in
  `svc2=`, `svc3=`, ... at item boundaries, and a port with more than 6 types is
  repeated. Older readers see only the first string.
- `mdns-cli` stops listening 100ms after the first answer to a name query.
- Queries are answered multicast; queries from a non-5353 source port are
  answered unicast with the query's ID and question, no cache-flush bit and a
  TTL of 10s (RFC 6762 section 6.7). Answers include only the related additional records
  (PTR → SRV/TXT → A/AAAA).

## Sync channel (port 5354, group 224.0.0.251, JSON)

Message `type` values:

- `announce{origin, seq, entries}`: on start/change a burst of 3, then every
  `--sync-interval` (default 30s). `removed` is reserved for origin removal.
- `snapshot_request{origin, reply_addr, max_replies}`: sent multicast by `mdns-cli` or a new
  node. A starting node retries after 1s, 2s and 4s until one responder has
  delivered every chunk, and sets `origin` so that it does not answer itself.
  A node hears a request once per interface it uses and answers it once.
  Every service node replies unicast with its aggregated registry split into
  `snapshot{origin, entries, chunk, chunks}` packets bounded to ~1230 bytes.
- `max_replies`: every node holds the whole registry, so clients and starting
  nodes ask only 3 to answer. Each node ranks the live origins it has heard
  announce from the requester's subnet by `sha256(reply_addr | origin)` and
  answers when it is among the first 3; origins learned through `--peer` do not
  count. The requester repeats the request without the field, which every node
  answers, when nobody has finished after 300ms or fewer than 3 have 200ms after
  the first. Nodes still fetching the registry after a start answer only that
  second request. Older versions ignore the field and always answer.
  Consumer nodes never reply.
- `bye{origin}`: graceful shutdown; receivers drop entries of that origin.

Merge rule: key = hostname; higher `seq` wins; equal `seq` breaks ties by
origin. An entry from the same origin with a later `started_at` replaces the
current one regardless of `seq` (daemon restart). Entries expire after
`3 × sync-interval` without refresh (minimum 6s), counted in the origin's interval; a repeated announce with the
same `seq` renews the TTL. Announce entries must carry `origin` equal to the
message origin, and snapshot replies are only sent when `reply_addr` matches
the source IP of the request. Senders finish in-flight announce bursts before
sending `bye`, so a late announce cannot resurrect a departed node.

Entry fields beyond hostname/IPs/services:

- `started_at`: when the origin daemon started (shown as `UPTIME`).
- `services[].changed_at`: last open/closed transition of that port.
- `age_ms`: in snapshots, how long ago the sender last heard the origin
  directly. Receivers set `expires_at = now - age_ms + ttl` and drop entries
  already older than the TTL, so peers relaying each other's snapshots cannot
  keep a dead host alive.
- `ttl_ms`: how long receivers keep the entry without hearing from the origin
  (three of the origin's sync intervals), clamped to 6s..24h. Receivers use
  their own TTL when it is absent (older versions).
- `conflict`: computed by the receiver, never trusted from the wire.

Consumers and `mdns-cli monitor` bind their sync socket to the group address on
Linux and macOS. A wildcard socket would take the unicast requests addressed to
a service node on the same host. Windows cannot bind to a group address, so
there the two still compete.

Conflicts are marked, never enforced. Each registry remembers every
`(hostname, origin)` claim seen within the TTL. Two live origins claiming one
hostname mark the entry `duplicate-hostname`; a `seq` jump above 1000 from the
same origin marks `seq-jump`. The marker lists each claim (origin, IPs, seq)
and is logged once by `mdnsd`. Snapshot readers synthesize the same marker
when responders disagree about a hostname.

## Cross-subnet

Multicast stays on one link. `--peer host[:port]` (repeatable or comma
separated; default port = `--sync-port`) bridges links with unicast on the
sync port:

- Every node with peers pulls each peer's aggregated snapshot every
  `--sync-interval` from a dedicated ephemeral socket (`reply_addr` is the
  routed source IP, so NAT between peers is not supported).
- Service nodes also push their announces and `bye` to peers.
- Only service nodes answer, so a peer must run `mdnsd serve`.
- `mdns-cli --peer` sends the same unicast requests alongside the link
  request; the collection window ends early only after every peer answered.

`mdnsd consume --peer ... --proxy-publish` (`internal/proxy`) republishes
peer-learned hosts on its link so system resolvers there can resolve them.
A host is proxied only if none of its IPs is inside any local interface
subnet and no conflicting claim has an on-link IP; at most 64 hosts. Records
are the normal A/AAAA/PTR/SRV/TXT set with the remote IPs and
`TXT via=<proxy origin>`; IP changes re-announce, removal sends goodbye. Only
sync-learned entries are proxied (never mDNS observations), so facing
proxies cannot loop.

## Container DNS (`--docker`)

`internal/dockerdns` runs in either mode on Linux and serves DNS (UDP and TCP
port 53) on the IPv4 address of `docker0`. Containers on the default bridge
query it directly; on user-defined networks Docker's embedded DNS forwards to
it.

- The address is polled every 2s, so Docker may start later, restart, or change
  the address. Bind failures are logged once per change and exposed as
  `docker_dns{listen, error}` in the status line.
- `<host>.local` is answered from the registry by hostname only, with TTL 10s.
  Known hosts get an immediate empty NOERROR for AAAA and other types, because
  resolvers that wait for both A and AAAA would otherwise stall. Unknown
  `.local` names get NXDOMAIN; they are never sent to mDNS or upstream.
- `--domain`, display names, and OS hostnames are not resolved: nodes choose
  them freely, so a LAN node could otherwise claim a public name.
- Other names go to the servers in the host's `/etc/resolv.conf` (first 3, own
  address excluded). SERVFAIL/REFUSED moves on at once, silence starts the next
  server after 1s, and the total is 3.5s, below the embedded DNS's 4s timeout.
- Only sources inside the subnet of a bridge whose ports are all `veth*` are
  served. A bridge with a NIC, bond, VLAN, or tap port may reach the LAN.
- mdnsd never edits `daemon.json` or the host's DNS settings. `mdns-cli doctor`
  compares `daemon.json` with what the daemon serves.

## Services and port status

- TCP only. Ports are declared with `--service <port>[:<type>[,<type>...]]`;
  service types are lowercase tokens matching `[a-z0-9][a-z0-9._-]{0,31}`
  (recommended: `http`, `https`, `ssh`, `openai-compatible`, `video`, `rtsp`).
  A port may carry several types and shares one open/closed state.
- Entries carry `services` in sync JSON: `{port, types, state, checked_at, changed_at}`.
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
4. With no usable interface at startup, both modes log the reason once and retry
   every 5s instead of exiting. A misspelled `--iface` therefore waits too.
   An interface that cannot be opened is retried on each rescan while the others
   are used; only when none works does the process exit.
5. A multicast self-check runs on startup in service mode.
6. Both modes rescan every 30s (`internal/daemon/ifaces.go`). The sync channel
   uses every selected interface: a new, re-plugged or re-addressed one gets new
   sockets and a fresh snapshot request, unchanged ones only renew
   their group membership, in case the interface went away and came back between
   two scans. Service mode re-publishes; consumer mode moves proxied records and queries all known
   hosts again. While a rescan fails nothing changes, and the first success
   after it reopens all sockets.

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
