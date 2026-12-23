import argparse, json, os, sys, time, struct, urllib.request
sys.path.insert(0, "/opt/v3.08/automation/trex_control_plane/interactive")
from trex.stl.api import *
from scapy.all import Ether, IP, UDP, Raw

GTPU_HDR = 16
LAT_PG = 7
OUTER_IP = 14
OUTER_UDP = OUTER_IP + 20
INNER_IP = OUTER_UDP + 8 + GTPU_HDR


def gtpu(teid, qfi, inner_len):
    return struct.pack("!BBHI", 0x34, 0xFF, 8 + inner_len, teid) + struct.pack("!HBB", 0, 0, 0x85) + bytes([1, 0x10, qfi & 0x3F, 0])


def inner(src, dst, size):
    pkt = IP(src=src, dst=dst) / UDP(sport=9000, dport=9000, chksum=0)
    return pkt / Raw(b"\x00" * max(0, size - len(pkt)))


def ul_stream(sessions, upf, sink, size, pps):
    s0 = sessions[0]
    raw_inner = bytes(inner(s0["ue_ip"], sink, size))
    pkt = Ether() / IP(src=s0["gnb_n3"], dst=upf) / UDP(sport=10000, dport=2152, chksum=0) / Raw(gtpu(s0["ul_teid"], s0["qfi"], len(raw_inner)) + raw_inner)
    vm = STLScVmRaw([
        STLVmFlowVar("gnb", value_list=[s["gnb_n3"] for s in sessions], size=4, op="inc", split_to_cores=False),
        STLVmFlowVar("teid", value_list=[s["ul_teid"] for s in sessions], size=4, op="inc", split_to_cores=False),
        STLVmFlowVar("ue", value_list=[s["ue_ip"] for s in sessions], size=4, op="inc", split_to_cores=False),
        STLVmFlowVar("sport", value_list=[10000 + i for i in range(len(sessions))], size=2, op="inc", split_to_cores=False),
        STLVmWrFlowVar("gnb", pkt_offset=OUTER_IP + 12),
        STLVmWrFlowVar("sport", pkt_offset=OUTER_UDP),
        STLVmWrFlowVar("teid", pkt_offset=OUTER_UDP + 8 + 4),
        STLVmWrFlowVar("ue", pkt_offset=INNER_IP + 12),
        STLVmFixIpv4(offset=OUTER_IP),
        STLVmFixIpv4(offset=INNER_IP),
    ], cache_size=len(sessions))
    return STLStream(packet=STLPktBuilder(pkt=pkt, vm=vm), mode=STLTXCont(pps=pps))


def latency_stream(s0, upf, sink, size, pps):
    if args.latency_baseline:
        pkt = Ether() / IP(src=args.latency_baseline, dst=sink) / UDP(sport=9001, dport=9001, chksum=0) / Raw(b"\x00" * max(0, size - 28))
        return STLStream(packet=STLPktBuilder(pkt=pkt), mode=STLTXCont(pps=pps), flow_stats=STLFlowLatencyStats(pg_id=LAT_PG))
    raw_inner = bytes(IP(src=s0["ue_ip"], dst=sink, id=0xFFFF) / UDP(sport=9001, dport=9001, chksum=0) / Raw(b"\x00" * max(0, size - 28)))
    pkt = Ether() / IP(src=s0["gnb_n3"], dst=upf) / UDP(sport=9999, dport=2152, chksum=0) / Raw(gtpu(s0["ul_teid"], s0["qfi"], len(raw_inner)) + raw_inner)
    return STLStream(packet=STLPktBuilder(pkt=pkt), mode=STLTXCont(pps=pps), flow_stats=STLFlowLatencyStats(pg_id=LAT_PG))


def percentile(hist, total, q):
    acc = 0
    for bucket in sorted(hist, key=float):
        acc += hist[bucket]
        if acc >= q * total:
            return float(bucket)
    return None


def dl_stream(sessions, sink, size, pps):
    pkt = Ether() / inner(sink, sessions[0]["ue_ip"], size)
    vm = STLScVmRaw([
        STLVmFlowVar("ue", value_list=[s["ue_ip"] for s in sessions], size=4, op="inc", split_to_cores=False),
        STLVmWrFlowVar("ue", pkt_offset=OUTER_IP + 16),
        STLVmFixIpv4(offset=OUTER_IP),
    ], cache_size=len(sessions))
    return STLStream(packet=STLPktBuilder(pkt=pkt, vm=vm), mode=STLTXCont(pps=pps))


def ella():
    return json.load(urllib.request.urlopen(args.ella + "/c.json", timeout=5))


def trial(gens, pps, size, dur):
    total = sum(len(g["sessions"]) for g in gens)
    for g in gens:
        c = g["client"]
        c.reset(ports=[0, 1])
        c.set_service_mode(ports=[0, 1], enabled=True)
        c.resolve(ports=[0, 1])
        c.set_service_mode(ports=[0, 1], enabled=False)
        share = pps * len(g["sessions"]) / total
        if args.direction in ("both", "uplink"):
            c.add_streams(ul_stream(g["sessions"], args.upf, g["sink"], size, share), ports=[0])
        if args.latency_pps and g is gens[0]:
            c.add_streams(latency_stream(g["sessions"][0], args.upf, g["sink"], size, args.latency_pps), ports=[0])
        if args.direction in ("both", "downlink"):
            c.add_streams(dl_stream(g["sessions"], g["sink"], size, share), ports=[1])
        c.clear_stats()
    ports = {"both": [0, 1], "uplink": [0], "downlink": [1]}[args.direction]
    e0 = ella()
    t0 = time.time()
    for g in gens:
        g["client"].start(ports=ports, force=True, core_mask=STLClient.CORE_MASK_PIN if len(ports) == 2 else STLClient.CORE_MASK_SPLIT)
    time.sleep(dur)
    for g in gens:
        g["client"].stop(ports=ports)
    elapsed = time.time() - t0
    e_stop = ella()
    time.sleep(3)
    e1 = ella()
    ul_tx = ul_rx = dl_tx = dl_rx = 0
    for g in gens:
        st = g["client"].get_stats()
        ul_tx += st[0]["opackets"]; ul_rx += st[1]["ipackets"]
        dl_tx += st[1]["opackets"]; dl_rx += st[0]["ipackets"]
    d = {k: e1[k] - e0[k] for k in e0}
    lat = {}
    if args.latency_pps:
        ls = gens[0]["client"].get_stats()["latency"].get(LAT_PG, {}).get("latency", {})
        hist = ls.get("histogram", {})
        n = sum(hist.values())
        lat = {"lat_avg_us": ls.get("average"), "lat_max_us": ls.get("total_max"), "lat_samples": n,
               "lat_p50_us": percentile(hist, n, 0.5) if n else None, "lat_p99_us": percentile(hist, n, 0.99) if n else None,
               "lat_dropped": gens[0]["client"].get_stats()["latency"].get(LAT_PG, {}).get("err_cntrs", {}).get("dropped")}
    r = {
        "pps_offered_per_dir": pps, "size": size, "generators": len(gens), "elapsed": elapsed,
        "ul_tx": ul_tx, "ul_rx": ul_rx, "dl_tx": dl_tx, "dl_rx": dl_rx, "ella": d,
        "ul_tx_pps": ul_tx / elapsed, "dl_tx_pps": dl_tx / elapsed,
        "ella_ul_loss": (d["n3_rx"] - d["n6_tx"]) / max(d["n3_rx"], 1),
        "ella_dl_loss": (d["n6_rx"] - d["n3_tx"]) / max(d["n6_rx"], 1),
        "nic_ul_miss": (ul_tx - d["n3_rx"]) / max(ul_tx, 1),
        "nic_dl_miss": (dl_tx - d["n6_rx"]) / max(dl_tx, 1),
        **lat,
        "ella_cpu_cores": e0["ncpu"] - (e_stop["cpu_idle_jiffies"] - e0["cpu_idle_jiffies"]) / os.sysconf("SC_CLK_TCK") / elapsed,
    }
    dirs = {"both": ["ul", "dl"], "uplink": ["ul"], "downlink": ["dl"]}[args.direction]
    r["ok"] = all(r["ella_%s_loss" % x] < args.loss and r["nic_%s_miss" % x] < args.miss for x in dirs)
    print(json.dumps(r), flush=True)
    return r


ap = argparse.ArgumentParser()
ap.add_argument("--gens", required=True)
ap.add_argument("--sessions", default="/tmp/perf/sessions.json")
ap.add_argument("--upf", required=True)
ap.add_argument("--ella", required=True)
ap.add_argument("--direction", choices=["both", "uplink", "downlink"], default="both")
ap.add_argument("--ues", type=int, default=4096)
ap.add_argument("--profile", type=int, default=1456)
ap.add_argument("--trial", type=int, default=10)
ap.add_argument("--loss", type=float, default=1e-4)
ap.add_argument("--miss", type=float, default=1e-3)
ap.add_argument("--rates", type=float, nargs="+", required=True)
ap.add_argument("--latency-pps", type=float, default=0)
ap.add_argument("--latency-baseline", default="")
args = ap.parse_args()

gens = json.load(open(args.gens))
allsess = json.load(open(args.sessions))
per_gen = max(1, args.ues // len(gens))
for g in gens:
    mine = [s for s in allsess if s["gnb_n3"] in set(g["gnbs"])]
    if not mine:
        sys.exit("no sessions for generator %s" % g["server"])
    g["sessions"] = mine[:per_gen]
    g["client"] = STLClient(server=g["server"])
    g["client"].connect()
    g["client"].acquire(ports=[0, 1], force=True)
for rate in args.rates:
    trial(gens, rate, args.profile, args.trial)
for g in gens:
    g["client"].disconnect()
