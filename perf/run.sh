#!/usr/bin/env bash
set -euo pipefail
D=$(cd "$(dirname "$0")" && pwd)
ROOT=$(dirname "$D")
CLOUD=${CLOUD:?set CLOUD=gcp or CLOUD=aws}
SSH_KEY=${SSH_KEY:-$HOME/.ssh/id_ed25519}
UES=${UES:-10000}
TREX_CORES=${TREX_CORES:-16}
GO_VERSION=${GO_VERSION:-$(awk '/^go /{print $2}' "$ROOT/go.mod")}
BUILD=$D/.build

eval "$(terraform -chdir="$D/$CLOUD" output -json | python3 -c '
import json, shlex, sys
for k, v in json.load(sys.stdin).items():
    v = v["value"]
    print("%s=%s" % (k.upper(), shlex.quote(" ".join(v) if isinstance(v, list) else str(v))))
')"
read -r -a TREX_PUB <<<"$TREX_PUBLIC_IPS"
read -r -a TREX_MGMT <<<"$TREX_MGMT_IPS"
read -r -a TREX_N3 <<<"$TREX_N3_IPS"
read -r -a TREX_N6 <<<"$TREX_N6_IPS"
read -r -a GNB_SPLIT <<<"$GNB_IPS_BY_TREX"

SSH_OPTS=(-i "$SSH_KEY" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=15 -o ServerAliveInterval=30)
host() {
  case $1 in
    ella) echo "$ELLA_PUBLIC_IP" ;;
    trex) echo "${TREX_PUB[0]}" ;;
    trex[0-9]*) echo "${TREX_PUB[${1#trex}]}" ;;
    *) echo "unknown host $1" >&2; exit 1 ;;
  esac
}
on() { local h; h=$(host "$1"); shift; ssh "${SSH_OPTS[@]}" "$SSH_USER@$h" "$@"; }
put() { local h; h=$(host "$1"); shift; scp -q "${SSH_OPTS[@]}" "$@" "$SSH_USER@$h:/tmp/perf/"; }
gens() { seq 0 $(( ${#TREX_PUB[@]} - 1 )); }

wait_boot() {
  for h in ella $(gens | sed 's/^/trex/'); do
    until on "$h" "test -f /var/lib/perf-boot-done && mkdir -p /tmp/perf" 2>/dev/null; do sleep 10; done
  done
}

build() {
  mkdir -p "$BUILD"
  (cd "$ROOT" && go build -trimpath -o "$BUILD/core-tester" ./cmd/core-tester)
  if [ "$ELLA_ARCH" = amd64 ]; then
    (cd "$ROOT" && go build -trimpath -o "$BUILD/core" ./cmd/core && go build -trimpath -o "$BUILD/provision" ./perf/provision)
  else
    (cd "$ROOT" && { git ls-files; find ui/dist -type f; } | sort -u | tar -czf "$BUILD/src.tgz" -T -)
  fi
}

build_ella() {
  if [ "$ELLA_ARCH" = amd64 ]; then
    put ella "$BUILD/core" "$BUILD/provision"
    return
  fi
  put ella "$BUILD/src.tgz"
  on ella "set -e
    [ -x /usr/local/go/bin/go ] || { curl -fsSL https://go.dev/dl/go$GO_VERSION.linux-$ELLA_ARCH.tar.gz | sudo tar -xz -C /usr/local; }
    rm -rf /tmp/perf/src && mkdir -p /tmp/perf/src && tar -xzf /tmp/perf/src.tgz -C /tmp/perf/src
    cd /tmp/perf/src && /usr/local/go/bin/go build -trimpath -o /tmp/perf/core ./cmd/core && /usr/local/go/bin/go build -trimpath -o /tmp/perf/provision ./perf/provision"
}

setup() {
  local mode=${1:-xdp-native}
  build
  wait_boot
  build_ella
  put ella "$D/vm/ella-setup.sh" "$D/vm/ella-counters.sh" "$D/vm/ella-counters-server.sh"
  on ella "FRESH=1 MODE=$mode QUEUES=${QUEUES:-} N3_IP=$ELLA_N3_IP N6_IP=$ELLA_N6_IP bash /tmp/perf/ella-setup.sh"
  on ella "/tmp/perf/provision -subscribers $UES"
  on ella "N3_IP=$ELLA_N3_IP N6_IP=$ELLA_N6_IP bash /tmp/perf/ella-counters-server.sh >/dev/null"
  for i in $(gens); do
    local lo=""
    [ "$i" = 0 ] && lo=$GNB_IPS
    put "trex$i" "$BUILD/core-tester" "$D/vm/trex-setup.sh" "$D/vm/trex-start.sh" "$D/vm/register.sh" "$D/vm/bench.py" "$D/vm/sweep.sh"
    on "trex$i" "N3_IP=${TREX_N3[$i]} N6_IP=${TREX_N6[$i]} N3_GW=$N3_GATEWAY N6_GW=$N6_GATEWAY GNB_IPS='$lo' bash /tmp/perf/trex-setup.sh"
  done
  register
  for i in $(gens); do on "trex$i" "bash /tmp/perf/trex-start.sh $TREX_CORES"; done
}

register() {
  on trex0 "ELLA_N2=$ELLA_MGMT_IP GNB_IPS='$GNB_IPS' UES=$UES bash /tmp/perf/register.sh"
}

mode() {
  local mode=${1:?usage: run.sh mode <xdp-native|tcx>}
  on ella "MODE=$mode QUEUES=${QUEUES:-} N3_IP=$ELLA_N3_IP N6_IP=$ELLA_N6_IP bash /tmp/perf/ella-setup.sh"
  register
}

sweep() {
  [ $# -ge 2 ] || { echo "usage: run.sh sweep <frame-size> <pps-per-direction>..." >&2; exit 1; }
  python3 - "$TREX_MGMT_IPS" "$TREX_N6_IPS" "$GNB_IPS_BY_TREX" > "$BUILD/gens.json" <<'PY'
import json, sys
mgmt, n6, gnbs = (a.split() for a in sys.argv[1:4])
print(json.dumps([{"server": m, "sink": s, "gnbs": g.split(",")} for m, s, g in zip(mgmt, n6, gnbs)]))
PY
  put trex0 "$BUILD/gens.json"
  for i in $(gens); do on "trex$i" "bash /tmp/perf/trex-start.sh $TREX_CORES" >/dev/null & done
  wait
  on trex0 "ELLA=http://$ELLA_MGMT_IP:9100 UPF=$ELLA_N3_IP UES_PER_RUN=${STREAM_UES:-4096} TRIAL=${TRIAL:-10} DIRECTION=${DIRECTION:-both} LATENCY_PPS=${LATENCY_PPS:-0} bash /tmp/perf/sweep.sh $*"
}

cmd=${1:-}; shift || true
case $cmd in
  setup) setup "$@" ;;
  mode) mode "$@" ;;
  sweep) sweep "$@" ;;
  ssh) h=${1:?usage: run.sh ssh <ella|trex|trexN> [command]}; shift; on "$h" "$@" ;;
  *) echo "usage: CLOUD=<gcp|aws> run.sh <setup [xdp-native|tcx] | mode <xdp-native|tcx> | sweep <size> <pps>... | ssh <ella|trexN> [cmd]>" >&2; exit 1 ;;
esac
