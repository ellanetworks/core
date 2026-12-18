#!/usr/bin/env bash
set -euo pipefail
D=$(cd "$(dirname "$0")" && pwd)
ROOT=$(dirname "$D")
CLOUD=${CLOUD:?set CLOUD=gcp or CLOUD=aws}
SSH_KEY=${SSH_KEY:-$HOME/.ssh/id_ed25519}
UES=${UES:-10000}
TREX_CORES=${TREX_CORES:-16}
BUILD=$D/.build

eval "$(terraform -chdir="$D/$CLOUD" output -json | python3 -c '
import json, shlex, sys
for k, v in json.load(sys.stdin).items():
    v = v["value"]
    print("%s=%s" % (k.upper(), shlex.quote(" ".join(v) if isinstance(v, list) else str(v))))
')"

SSH_OPTS=(-i "$SSH_KEY" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=15 -o ServerAliveInterval=30)
host() { case $1 in ella) echo "$ELLA_PUBLIC_IP";; trex) echo "$TREX_PUBLIC_IP";; *) echo "unknown host $1" >&2; exit 1;; esac; }
on() { local h; h=$(host "$1"); shift; ssh "${SSH_OPTS[@]}" "$SSH_USER@$h" "$@"; }
put() { local h; h=$(host "$1"); shift; scp -q "${SSH_OPTS[@]}" "$@" "$SSH_USER@$h:/tmp/perf/"; }

wait_boot() {
  for h in ella trex; do
    until on "$h" "test -f /var/lib/perf-boot-done && mkdir -p /tmp/perf" 2>/dev/null; do sleep 10; done
  done
}

build() {
  mkdir -p "$BUILD"
  (cd "$ROOT" && go build -trimpath -o "$BUILD/core" ./cmd/core && go build -trimpath -o "$BUILD/core-tester" ./cmd/core-tester && go build -trimpath -o "$BUILD/provision" ./perf/provision)
}

setup() {
  local mode=${1:-xdp-native}
  build
  wait_boot
  put ella "$BUILD/core" "$BUILD/provision" "$D/vm/ella-setup.sh" "$D/vm/ella-counters.sh" "$D/vm/ella-counters-server.sh"
  on ella "MODE=$mode QUEUES=${QUEUES:-} N3_IP=$ELLA_N3_IP N6_IP=$ELLA_N6_IP bash /tmp/perf/ella-setup.sh"
  on ella "/tmp/perf/provision -subscribers $UES"
  on ella "N3_IP=$ELLA_N3_IP N6_IP=$ELLA_N6_IP bash /tmp/perf/ella-counters-server.sh >/dev/null"
  put trex "$BUILD/core-tester" "$D/vm/trex-setup.sh" "$D/vm/trex-start.sh" "$D/vm/register.sh" "$D/vm/bench.py" "$D/vm/sweep.sh"
  on trex "N3_IP=$TREX_N3_IP N6_IP=$TREX_N6_IP N3_GW=$N3_GATEWAY N6_GW=$N6_GATEWAY GNB_IPS='$GNB_IPS' bash /tmp/perf/trex-setup.sh"
  on trex "ELLA_N2=$ELLA_MGMT_IP GNB_IPS='$GNB_IPS' UES=$UES bash /tmp/perf/register.sh"
  on trex "bash /tmp/perf/trex-start.sh $TREX_CORES"
}

mode() {
  local mode=${1:?usage: run.sh mode <xdp-native|tcx>}
  on ella "MODE=$mode QUEUES=${QUEUES:-} N3_IP=$ELLA_N3_IP N6_IP=$ELLA_N6_IP bash /tmp/perf/ella-setup.sh"
  on trex "ELLA_N2=$ELLA_MGMT_IP GNB_IPS='$GNB_IPS' UES=$UES bash /tmp/perf/register.sh"
}

sweep() {
  [ $# -ge 2 ] || { echo "usage: run.sh sweep <frame-size|imix> <pps-per-direction>..." >&2; exit 1; }
  on trex "ELLA=http://$ELLA_MGMT_IP:9100 UPF=$ELLA_N3_IP SINK=$TREX_N6_IP TREX_CORES=$TREX_CORES TRIAL=${TRIAL:-10} DIRECTION=${DIRECTION:-both} bash /tmp/perf/sweep.sh $*"
}

cmd=${1:-}; shift || true
case $cmd in
  setup) setup "$@" ;;
  mode) mode "$@" ;;
  sweep) sweep "$@" ;;
  ssh) h=${1:?usage: run.sh ssh <ella|trex> [command]}; shift; on "$h" "$@" ;;
  *) echo "usage: CLOUD=<gcp|aws> run.sh <setup [xdp-native|tcx] | mode <xdp-native|tcx> | sweep <size> <pps>... | ssh <ella|trex> [cmd]>" >&2; exit 1 ;;
esac
