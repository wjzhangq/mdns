# mdns

LAN hostname registration and peer-to-peer discovery over mDNS, written in Go.

Every machine that provides a service runs `mdnsd <hostname> [ports...]`. It publishes
`<hostname>.local` via standard mDNS (so the OS resolver works out of the box) and
syncs a registry with its peers so any new device can enumerate all registered hosts
in one request. `mdns-cli` lists and queries hosts, ports, and port states.

See [plan.md](plan.md) for the full design and [docs/design.md](docs/design.md) for
protocol and per-OS code layout.

## Build

```bash
make build          # host OS/arch -> bin/<os>-<arch>/
make build-all      # darwin/linux/windows cross builds
make test
make cross-check
```

Platform-specific code is isolated by build tags:

| Concern | Files |
|---|---|
| Interface selection / default route / resolver hints | `internal/platform/iface_linux.go`, `iface_darwin.go`, `iface_windows.go` |
| Socket reuse / multicast interface | `internal/netutil/net_unix.go` (+ `reuse_linux.go`, `reuse_darwin.go`), `internal/netutil/net_windows.go` |
| Service install | `internal/service/service_linux.go`, `service_darwin.go`, `service_windows.go` |

## Usage

```bash
# Service node: publish dev-01.local with TCP ports 8080 and 3000
mdnsd dev-01 8080,3000 --name "Build 01" --domain dev-01.corp

# Consumer node: maintain a local in-memory registry only, never published
mdnsd

# Install as a system service (systemd / launchd / Windows scheduled task)
sudo mdnsd service install -- dev-01 8080,3000 --name "Build 01"

# Client
mdns-cli list
mdns-cli query dev-01            # or dev-01.corp, display name, OS hostname
mdns-cli query dev-01 --verify-ports
mdns-cli doctor
```

`.local` names resolve through the OS mDNS resolver (Bonjour on macOS, DNS Client
on Windows Private networks, systemd-resolved/nss-mdns on Linux). No hosts edits
and no local DNS proxy are used.
