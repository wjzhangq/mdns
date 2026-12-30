#!/usr/bin/env bash
# End-to-end checks for --system-dns on a real Linux host with systemd and
# Docker. Run as root on a disposable machine or CI runner:
#   sudo env "PATH=$PATH" bash scripts/e2e-systemdns.sh
set -euo pipefail

if [[ "$(uname -s)" != "Linux" ]]; then
  echo "e2e-systemdns: Linux only" >&2
  exit 1
fi
if [[ "$(id -u)" != 0 ]]; then
  echo "e2e-systemdns: must run as root (use sudo)" >&2
  exit 1
fi

for cmd in go systemctl journalctl docker dig ip hostname setpriv; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "e2e-systemdns: missing command $cmd" >&2
    exit 1
  fi
done
if ! docker info >/dev/null 2>&1; then
  echo "e2e-systemdns: Docker daemon is not reachable" >&2
  exit 1
fi

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$REPO"

SERVICE_UNIT=/etc/systemd/system/mdnsd.service
if [[ -e "$SERVICE_UNIT" ]]; then
  echo "e2e-systemdns: $SERVICE_UNIT already exists; refusing to overwrite an installed service" >&2
  exit 1
fi

IMAGE=alpine:3.20
EXPECTED_UPSTREAM_IP=192.0.2.123
NET_NAME=mdnsd-e2e-net

log() { printf '==> %s\n' "$*"; }

diagnose() {
  echo "--- mdnsd service status ---" >&2
  "$WORK/mdnsd" service status >&2 2>&1 || true
  echo "--- journalctl -u mdnsd.service ---" >&2
  journalctl -u mdnsd.service -n 50 --no-pager >&2 2>&1 || true
  echo "--- fakeupstream.log ---" >&2
  cat "$WORK/fakeupstream.log" >&2 2>&1 || true
}

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  if declare -F diagnose >/dev/null; then diagnose; fi
  exit 1
}

# wait_until TIMEOUT_SECONDS DESCRIPTION COMMAND...
wait_until() {
  local timeout=$1 desc=$2
  shift 2
  local end=$((SECONDS + timeout))
  until "$@" >/dev/null 2>&1; do
    if ((SECONDS >= end)); then
      fail "timed out waiting for $desc"
    fi
    sleep 0.2
  done
}

WORK=$(mktemp -d /opt/mdnsd-e2e.XXXXXX)
chmod 755 "$WORK"
INSTALLED=0
RESOLV_CHANGED=0
BACKUP_RESOLV="$WORK/resolv.conf.bak"
FAKE_PID=""
NOBODY_PID=""

cleanup() {
  local rc=$?
  trap - EXIT INT TERM
  set +e
  if [[ -n "$NOBODY_PID" ]]; then
    kill "$NOBODY_PID" 2>/dev/null
    wait "$NOBODY_PID" 2>/dev/null
  fi
  if [[ -n "$FAKE_PID" ]]; then
    kill "$FAKE_PID" 2>/dev/null
    wait "$FAKE_PID" 2>/dev/null
  fi
  if [[ "$INSTALLED" == 1 ]]; then
    "$WORK/mdnsd" service uninstall >/dev/null 2>&1
  fi
  if [[ "$RESOLV_CHANGED" == 1 && -f "$BACKUP_RESOLV" ]]; then
    cat "$BACKUP_RESOLV" > /etc/resolv.conf
  fi
  docker network rm "$NET_NAME" >/dev/null 2>&1
  if [[ "${WORK:-}" == /opt/mdnsd-e2e.* ]]; then
    rm -rf -- "$WORK"
  fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Build outside /tmp on purpose: the rootless systemd unit has a private /tmp
# and only sees the "other" permission bits, which checkRootlessExe enforces.
log "building binaries in $WORK"
CGO_ENABLED=0 go build -o "$WORK/mdnsd" ./cmd/mdnsd || fail "go build mdnsd"
CGO_ENABLED=0 go build -o "$WORK/fakeupstream" ./internal/systemdns/testdata/fakeupstream || fail "go build fakeupstream"
chmod 755 "$WORK/mdnsd" "$WORK/fakeupstream"

: >"$WORK/fakeupstream.log"
log "starting fake upstream DNS on a free loopback address"
# Hosts with systemd-resolved already listen on 127.0.0.53:53 and
# 127.0.0.54:53, so probe candidate addresses until one can be bound.
FAKE_UPSTREAM=""
for last in $(seq 54 73); do
  addr=127.0.0.$last
  "$WORK/fakeupstream" "$addr:53" >>"$WORK/fakeupstream.log" 2>&1 &
  pid=$!
  sleep 0.3
  if kill -0 "$pid" 2>/dev/null; then
    FAKE_UPSTREAM=$addr
    FAKE_PID=$pid
    break
  fi
  wait "$pid" 2>/dev/null || true
done
[[ -n "$FAKE_UPSTREAM" ]] || fail "no free loopback address for fake upstream"
log "fake upstream DNS listening on $FAKE_UPSTREAM:53"
wait_until 5 "fake upstream" bash -c "[[ \"\$(dig +short @$FAKE_UPSTREAM example.test A 2>/dev/null)\" == $EXPECTED_UPSTREAM_IP ]]"

# Pull the test image before /etc/resolv.conf points at the fake upstream,
# which only resolves example.test and NXDOMAINs everything else.
docker image inspect "$IMAGE" >/dev/null 2>&1 || docker pull "$IMAGE" >/dev/null

log "pointing /etc/resolv.conf at the fake upstream"
cp /etc/resolv.conf "$BACKUP_RESOLV" || fail "backup /etc/resolv.conf"
{
  echo "nameserver $FAKE_UPSTREAM"
  cat "$BACKUP_RESOLV"
} >"$WORK/resolv.conf.new"
cat "$WORK/resolv.conf.new" > /etc/resolv.conf
RESOLV_CHANGED=1

log "installing systemd service with --system-dns"
"$WORK/mdnsd" service install -- serve --system-dns --host e2e-host || fail "service install"
INSTALLED=1
wait_until 15 "host DNS listener" bash -c "'$WORK/mdnsd' service status | grep -q 'system dns on 127.0.0.1:53'"

STATUS=$("$WORK/mdnsd" service status)
HOST=$(sed -n 's/.*Local daemon: serve \([^ ]*\)\.local .*/\1/p' <<<"$STATUS" | head -n 1)
[[ -n "$HOST" ]] || fail "could not parse hostname from status: $STATUS"

BRIDGE_IP=$(ip -4 -o addr show dev docker0 | awk '{print $4}' | cut -d/ -f1 | head -n 1)
[[ -n "$BRIDGE_IP" ]] || fail "docker0 has no IPv4 address"
grep -q "system dns on 127.0.0.1:53 and $BRIDGE_IP:53" <<<"$STATUS" \
  || fail "status does not report both listeners: $STATUS"

log "checking systemd sandbox"
UNIT_PROPS=$(systemctl show mdnsd.service -p DynamicUser -p NoNewPrivileges -p AmbientCapabilities -p CapabilityBoundingSet)
grep -qx 'DynamicUser=yes' <<<"$UNIT_PROPS" || fail "DynamicUser not enabled: $UNIT_PROPS"
grep -qx 'NoNewPrivileges=yes' <<<"$UNIT_PROPS" || fail "NoNewPrivileges not enabled: $UNIT_PROPS"
check_bind_cap() {
  local key=$1 line val
  line=$(grep "^$key=" <<<"$UNIT_PROPS") || return 1
  val=${line#*=}
  case "${val,,}" in
    cap_net_bind_service|1024) return 0 ;;
    *) return 1 ;;
  esac
}
check_bind_cap AmbientCapabilities || fail "unexpected AmbientCapabilities: $UNIT_PROPS"
check_bind_cap CapabilityBoundingSet || fail "unexpected CapabilityBoundingSet: $UNIT_PROPS"

PID=$(systemctl show mdnsd.service -p MainPID --value)
[[ "$PID" =~ ^[0-9]+$ && "$PID" -gt 0 ]] || fail "no main PID: $PID"
UID_REAL=$(awk '/^Uid:/ {print $2}' "/proc/$PID/status")
[[ "$UID_REAL" != 0 ]] || fail "service runs as root"
for field in CapPrm CapEff CapBnd; do
  val=$(awk -v f="${field}:" '$1 == f {print $2}' "/proc/$PID/status")
  [[ "$val" == "0000000000000400" ]] || fail "$field=$val, want only CAP_NET_BIND_SERVICE (0000000000000400)"
done
NNP=$(awk '/^NoNewPrivs:/ {print $2}' "/proc/$PID/status")
[[ "$NNP" == 1 ]] || fail "NoNewPrivs=$NNP, want 1"

log "checking host DNS answers (UDP and TCP)"
query_comments() {
  local server=$1 name=$2 type=$3
  shift 3
  dig @"$server" "$name" "$type" "$@" +noall +comments
}
query_short() {
  local server=$1 name=$2 type=$3
  shift 3
  dig +short @"$server" "$name" "$type" "$@"
}

for proto in udp tcp; do
  extra=()
  if [[ "$proto" == tcp ]]; then extra=(+tcp); fi

  A=$(query_short 127.0.0.1 "$HOST.local" A "${extra[@]}")
  [[ -n "$A" ]] || fail "$proto: no A answer for $HOST.local"
  PUB_IP=$(head -n 1 <<<"$A")
  LOCAL_IPS=$(hostname -I)
  while IFS= read -r ip; do
    grep -qw "$ip" <<<"$LOCAL_IPS" || fail "$proto: A answer $ip is not a local address"
  done <<<"$A"

  C=$(query_comments 127.0.0.1 "$HOST.local" AAAA "${extra[@]}")
  grep -q 'status: NOERROR' <<<"$C" || fail "$proto: AAAA status: $C"
  grep -q 'ANSWER: 0,' <<<"$C" || fail "$proto: AAAA should be an empty NOERROR: $C"

  C=$(query_comments 127.0.0.1 nope.local A "${extra[@]}")
  grep -q 'status: NXDOMAIN' <<<"$C" || fail "$proto: unknown .local should be NXDOMAIN: $C"

  F=$(query_short 127.0.0.1 example.test A "${extra[@]}")
  [[ "$F" == "$EXPECTED_UPSTREAM_IP" ]] || fail "$proto: forwarded answer '$F', want $EXPECTED_UPSTREAM_IP"
done

log "checking Docker containers"
OUT=$(docker run --rm --dns "$BRIDGE_IP" "$IMAGE" nslookup "$HOST.local" 2>&1) \
  || fail "container lookup of $HOST.local failed: $OUT"
grep -q "$PUB_IP" <<<"$OUT" || fail "container did not get $PUB_IP: $OUT"

set +e
OUT=$(docker run --rm --dns "$BRIDGE_IP" "$IMAGE" nslookup nope.local 2>&1)
RC=$?
set -e
if [[ "$RC" == 0 ]] && ! grep -qi "can't find\|NXDOMAIN" <<<"$OUT"; then
  fail "container resolved unknown .local name: $OUT"
fi

OUT=$(docker run --rm --dns "$BRIDGE_IP" "$IMAGE" nslookup example.test 2>&1) \
  || fail "container forwarding lookup failed: $OUT"
grep -q "$EXPECTED_UPSTREAM_IP" <<<"$OUT" || fail "container did not get forwarded answer: $OUT"

docker network rm "$NET_NAME" >/dev/null 2>&1 || true
docker network create --driver bridge "$NET_NAME" >/dev/null
OUT=$(docker run --rm --network "$NET_NAME" --dns "$BRIDGE_IP" "$IMAGE" nslookup "$HOST.local" 2>&1) \
  || fail "custom-bridge container lookup failed: $OUT"
grep -q "$PUB_IP" <<<"$OUT" || fail "custom-bridge container did not get $PUB_IP: $OUT"

log "checking permission hint without CAP_NET_BIND_SERVICE"
"$WORK/mdnsd" service uninstall || fail "service uninstall"
INSTALLED=0
mkdir -p "$WORK/nobody-state"
chown 65534:65534 "$WORK/nobody-state"
setpriv --reuid=65534 --regid=65534 --clear-groups \
  "$WORK/mdnsd" consume --system-dns --state-dir "$WORK/nobody-state" \
  >"$WORK/nobody.log" 2>&1 &
NOBODY_PID=$!
wait_until 5 "permission hint" grep -q "permission denied binding port 53; grant once: sudo setcap" "$WORK/nobody.log"
kill -0 "$NOBODY_PID" || fail "daemon exited instead of retrying after bind permission error"
kill "$NOBODY_PID" 2>/dev/null || true
wait "$NOBODY_PID" 2>/dev/null || true
NOBODY_PID=""

log "all system-dns end-to-end checks passed"
