#!/usr/bin/env bash
set -euo pipefail
: "${ELLA_N2:?}" "${GNB_IPS:?}"
UES=${UES:-10000}
for p in $(pgrep -x core-tester); do sudo kill -INT "$p"; done
sleep 3
for p in $(pgrep -x core-tester); do sudo kill -9 "$p"; done
sudo rm -f /tmp/perf/sessions.json
MGMT=$(ip route show default | awk '{print $5; exit}')
N2=$(ip -4 -br a show "$MGMT" | awk '{split($3,a,"/"); print a[1]}')
args=(); i=0
for ip in $GNB_IPS; do args+=(--gnb "g$i,n2=$N2,n3=$ip"); i=$((i + 1)); done
sudo nohup core-tester run gnb/scale --ella-core-n2-address "$ELLA_N2:38412" "${args[@]}" --ues "$UES" --start-imsi 001017000000001 \
  --concurrency "${CONCURRENCY:-64}" --probe-every 0 --hold 72h --sessions-out /tmp/perf/sessions.json > /tmp/perf/core-tester.log 2>&1 &
for _ in $(seq 1 120); do [ -s /tmp/perf/sessions.json ] && break; sleep 5; done
[ -s /tmp/perf/sessions.json ] || { tail -20 /tmp/perf/core-tester.log; exit 1; }
echo "sessions: $(sudo python3 -c 'import json; print(len(json.load(open("/tmp/perf/sessions.json"))))')"
