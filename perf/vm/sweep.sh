#!/usr/bin/env bash
set -uo pipefail
: "${ELLA:?}" "${UPF:?}"
SIZE=$1; shift
OUT=/tmp/perf/results/$SIZE-${DIRECTION:-both}-$(date +%Y%m%dT%H%M%S).jsonl
mkdir -p /tmp/perf/results
sudo timeout 900 python3 /tmp/perf/bench.py --gens /tmp/perf/gens.json --ella "$ELLA" --upf "$UPF" --ues "${UES_PER_RUN:-4096}" \
  --direction "${DIRECTION:-both}" --profile "$SIZE" --trial "${TRIAL:-10}" --latency-pps "${LATENCY_PPS:-0}" --rates "$@" 2>&1 | tee /tmp/perf/bench.log | grep "^{" > "$OUT"
[ -s "$OUT" ] || { tail -20 /tmp/perf/bench.log; exit 1; }
python3 - "$OUT" <<'PY'
import json, sys
best = None
print("offered Mpps/dir | Ella in UL/DL | Ella out UL/DL | Gbps out UL/DL | Ella loss UL/DL | pre-Ella miss UL/DL | Ella cores | result")
for line in open(sys.argv[1]):
    t = json.loads(line); e = t["ella"]; T = t["elapsed"]
    ul, dl = e["n6_tx"] / T / 1e6, e["n3_tx"] / T / 1e6
    print("%5.2f | %5.2f %5.2f | %5.2f %5.2f | %5.1f %5.1f | %.3f%% %.3f%% | %.3f%% %.3f%% | %4.1f | %s" % (
        t["pps_offered_per_dir"] / 1e6, e["n3_rx"] / T / 1e6, e["n6_rx"] / T / 1e6, ul, dl,
        ul * t["size"] * 8 / 1e3, dl * t["size"] * 8 / 1e3,
        t["ella_ul_loss"] * 100, t["ella_dl_loss"] * 100, t["nic_ul_miss"] * 100, t["nic_dl_miss"] * 100,
        t["ella_cpu_cores"], "pass" if t["ok"] else "LOSS"))
    if t["ok"] and (best is None or ul + dl > best):
        best = ul + dl
    if t.get("lat_samples"):
        print("      latency us: avg %.1f p50 %s p99 %s max %s samples %d dropped %s" % (t["lat_avg_us"], t["lat_p50_us"], t["lat_p99_us"], t["lat_max_us"], t["lat_samples"], t["lat_dropped"]))
print("best passing total (UL+DL) Mpps:", "none" if best is None else "%.2f" % best)
print("raw:", sys.argv[1])
PY
