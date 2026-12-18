#!/usr/bin/env bash
set -uo pipefail
: "${ELLA:?}" "${UPF:?}" "${SINK:?}"
SIZE=$1; shift
OUT=/tmp/perf/results/$SIZE-$(date +%Y%m%dT%H%M%S).jsonl
mkdir -p /tmp/perf/results
bash /tmp/perf/trex-start.sh "${TREX_CORES:-16}" >/dev/null || exit 1
for r in "$@"; do
  sudo timeout 180 python3 /tmp/perf/bench.py --ella "$ELLA" --upf "$UPF" --sink "$SINK" --ues "${STREAM_UES:-1024}" \
    --direction "${DIRECTION:-both}" --profile "$SIZE" --fixed "$r" --trial "${TRIAL:-10}" --out /tmp/perf/last.json 2>&1 | grep "^{" >> "$OUT"
done
python3 - "$OUT" <<'PY'
import json, sys
best = None
print("offered Mpps/dir | Ella in UL/DL | Ella out UL/DL | Ella loss UL/DL | pre-Ella miss UL/DL | Ella cores | result")
for line in open(sys.argv[1]):
    t = json.loads(line); e = t["ella"]; T = t["elapsed"]
    ul, dl = e["n6_tx"] / T / 1e6, e["n3_tx"] / T / 1e6
    print("%5.2f | %5.2f %5.2f | %5.2f %5.2f | %.3f%% %.3f%% | %.3f%% %.3f%% | %4.1f | %s" % (
        t["pps_offered_per_dir"] / 1e6, e["n3_rx"] / T / 1e6, e["n6_rx"] / T / 1e6, ul, dl,
        t["ella_ul_loss"] * 100, t["ella_dl_loss"] * 100, t["nic_ul_miss"] * 100, t["nic_dl_miss"] * 100,
        t["ella_cpu_cores"], "pass" if t["ok"] else "LOSS"))
    if t["ok"] and (best is None or ul + dl > best):
        best = ul + dl
print("best passing total (UL+DL) Mpps:", "none" if best is None else "%.2f" % best)
print("raw:", sys.argv[1])
PY
