#!/usr/bin/env bash
set -uo pipefail
CORES=${1:-16}
for p in $(pgrep -x _t-rex-64); do sudo kill "$p"; done
for _ in $(seq 1 30); do pgrep -x _t-rex-64 >/dev/null || break; sleep 1; done
sleep 3
cd /opt/v3.08 && (sudo setsid nohup ./t-rex-64 -i -c "$CORES" --no-watchdog > /tmp/perf/trex.log 2>&1 < /dev/null &)
for _ in $(seq 1 60); do sleep 2; grep -q "Per port stats" /tmp/perf/trex.log && break; done
if pgrep -x _t-rex-64 >/dev/null; then echo "trex up: $(grep -oE 'max cores for 2 ports *: *[0-9]+' /tmp/perf/trex.log | head -1)"; else tail -20 /tmp/perf/trex.log; exit 1; fi
