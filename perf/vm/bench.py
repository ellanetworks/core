import argparse, json, os, sys, time, struct, urllib.request
sys.path.insert(0, "/opt/v3.08/automation/trex_control_plane/interactive")
from trex.stl.api import *
from scapy.all import Ether, IP, UDP, Raw

IMIX = [(46, 7), (494, 4), (1456, 1)]

def gtpu(teid, qfi, inner_len):
    ext = bytes([1, 0x10, qfi & 0x3f, 0])
    length = 4 + 4 + inner_len
    return struct.pack("!BBHI", 0x34, 0xFF, length, teid) + struct.pack("!HBB", 0, 0, 0x85) + ext

def inner(src, dst, sport, size):
    pkt = IP(src=src, dst=dst) / UDP(sport=sport, dport=9000)
    return pkt / Raw(b"\x00" * max(0, size - len(pkt)))

def streams(sessions, sizes, pps_per_dir):
    ul, dl = [], []
    total_w = sum(w for _, w in sizes)
    per_ue = pps_per_dir / len(sessions)
    for i, s in enumerate(sessions):
        sport = 10000 + i
        for size, w in sizes:
            rate = per_ue * w / total_w
            inn = inner(s["ue_ip"], args.sink, sport, size)
            raw_inner = bytes(inn)
            outer = Ether() / IP(src=s["gnb_n3"], dst=args.upf) / UDP(sport=sport, dport=2152) / Raw(gtpu(s["ul_teid"], s["qfi"], len(raw_inner)) + raw_inner)
            ul.append(STLStream(packet=STLPktBuilder(pkt=outer), mode=STLTXCont(pps=rate)))
            d = Ether() / inner(args.sink, s["ue_ip"], sport, size)
            dl.append(STLStream(packet=STLPktBuilder(pkt=d), mode=STLTXCont(pps=rate)))
    return ul, dl

def avg_frame(sizes):
    tw = sum(w for _, w in sizes)
    return sum(s * w for s, w in sizes) / tw

def ella():
    return json.load(urllib.request.urlopen(args.ella + "/c.json", timeout=5))

def trial(c, sessions, sizes, pps, dur):
    c.reset(ports=[0, 1])
    c.set_service_mode(ports=[0, 1], enabled=True)
    c.resolve(ports=[0, 1])
    c.set_service_mode(ports=[0, 1], enabled=False)
    ul, dl = streams(sessions, sizes, pps)
    if args.direction in ("both", "uplink"):
        c.add_streams(ul, ports=[0])
    if args.direction in ("both", "downlink"):
        c.add_streams(dl, ports=[1])
    c.clear_stats()
    e0 = ella()
    t0 = time.time()
    ports = {"both": [0, 1], "uplink": [0], "downlink": [1]}[args.direction]
    c.start(ports=ports, force=True)
    time.sleep(dur)
    c.stop(ports=ports)
    elapsed = time.time() - t0
    e_stop = ella()
    time.sleep(3)
    e1 = ella()
    st = c.get_stats()
    d = {k: e1[k] - e0[k] for k in e0}
    ul_tx, ul_rx = st[0]["opackets"], st[1]["ipackets"]
    dl_tx, dl_rx = st[1]["opackets"], st[0]["ipackets"]
    r = {
        "pps_offered_per_dir": pps,
        "ul_tx": ul_tx, "ul_rx": ul_rx, "dl_tx": dl_tx, "dl_rx": dl_rx,
        "ul_loss": (ul_tx - ul_rx) / ul_tx if ul_tx else 1.0,
        "dl_loss": (dl_tx - dl_rx) / dl_tx if dl_tx else 1.0,
        "elapsed": elapsed,
        "ul_tx_pps": ul_tx / elapsed, "ul_rx_pps": ul_rx / elapsed, "dl_tx_pps": dl_tx / elapsed, "dl_rx_pps": dl_rx / elapsed,
    }
    r["ella"] = d
    r["ella_ul_loss"] = (d["n3_rx"] - d["n6_tx"]) / max(d["n3_rx"], 1)
    r["ella_dl_loss"] = (d["n6_rx"] - d["n3_tx"]) / max(d["n6_rx"], 1)
    r["e2e_ok"] = max(r["ul_loss"], r["dl_loss"]) < args.e2e_loss
    inner_bits = avg_frame(sizes) * 8
    r["ul_rx_gbps_inner"] = r["ul_rx_pps"] * inner_bits / 1e9
    r["dl_rx_gbps_inner"] = r["dl_rx_pps"] * inner_bits / 1e9
    r["nic_ul_miss"] = (ul_tx - d["n3_rx"]) / max(ul_tx, 1)
    r["nic_dl_miss"] = (dl_tx - d["n6_rx"]) / max(dl_tx, 1)
    r["ella_cpu_cores"] = (e_stop["cpu_busy_jiffies"] - e0["cpu_busy_jiffies"]) / os.sysconf("SC_CLK_TCK") / elapsed
    dirs = {"both": ["ul", "dl"], "uplink": ["ul"], "downlink": ["dl"]}[args.direction]
    r["ok"] = all(r["ella_%s_loss" % x] < args.loss and r["nic_%s_miss" % x] < 1e-3 for x in dirs)
    print(json.dumps(r), flush=True)
    return r

ap = argparse.ArgumentParser()
ap.add_argument("--sessions", default="/tmp/perf/sessions.json")
ap.add_argument("--upf", required=True)
ap.add_argument("--direction", choices=["both", "uplink", "downlink"], default="both")
ap.add_argument("--sink", required=True)
ap.add_argument("--ues", type=int, default=1024)
ap.add_argument("--profile", default="1456")
ap.add_argument("--lo", type=float, default=0.1e6)
ap.add_argument("--hi", type=float, default=12e6)
ap.add_argument("--trial", type=int, default=30)
ap.add_argument("--hold", type=int, default=600)
ap.add_argument("--loss", type=float, default=1e-4)
ap.add_argument("--precision", type=float, default=0.02)
ap.add_argument("--fixed", type=float, default=0)
ap.add_argument("--out", default="/tmp/perf/result.json")
ap.add_argument("--ella", required=True)
ap.add_argument("--e2e-loss", type=float, default=1e-3)
args = ap.parse_args()

allsess = json.load(open(args.sessions))
by_gnb = {}
for s in allsess:
    by_gnb.setdefault(s["gnb_n3"], []).append(s)
sessions = []
while len(sessions) < args.ues:
    for g in sorted(by_gnb):
        if by_gnb[g] and len(sessions) < args.ues:
            sessions.append(by_gnb[g].pop())
sizes = IMIX if args.profile == "imix" else [(int(args.profile), 1)]

c = STLClient()
c.connect()
c.acquire(ports=[0, 1], force=True)
results = {"profile": args.profile, "ues": len(sessions), "gnbs": len(by_gnb), "trials": []}
if args.fixed:
    results["trials"].append(trial(c, sessions, sizes, args.fixed, args.trial))
else:
    lo, hi, best = args.lo, args.hi, None
    r = trial(c, sessions, sizes, hi, args.trial)
    results["trials"].append(r)
    if r["ok"]:
        best = r
    else:
        while (hi - lo) / hi > args.precision:
            mid = (lo + hi) / 2
            r = trial(c, sessions, sizes, mid, args.trial)
            results["trials"].append(r)
            if r["ok"]:
                lo, best = mid, r
            else:
                hi = mid
    if best and args.hold:
        h = trial(c, sessions, sizes, best["pps_offered_per_dir"], args.hold)
        results["hold"] = h
    results["best"] = best
json.dump(results, open(args.out, "w"), indent=1)
c.disconnect()
