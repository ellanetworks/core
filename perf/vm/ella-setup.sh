#!/usr/bin/env bash
set -euo pipefail
MODE=${MODE:-xdp-native}
: "${N3_IP:?}" "${N6_IP:?}"
ifof() { ip -4 -o addr show | awk -v a="$1" 'index($4,a"/")==1{print $2}'; }
cidr() { ip -4 -o addr show | awk -v a="$1" 'index($4,a"/")==1{print $4}'; }
maxq() { ethtool -l "$1" | awk '/maximums/{f=1} /Current/{f=0} f&&/^(RX|Combined):/{if($2+0>m)m=$2+0} END{print m}'; }
setq() { sudo ethtool -L "$1" combined "$2" 2>/dev/null || sudo ethtool -L "$1" rx "$2" tx "$2"; }
MGMT=$(ip route show default | awk '{print $5; exit}')
MGMT_IP=$(ip -4 -br a show "$MGMT" | awk '{split($3,a,"/"); print a[1]}')
N3=$(ifof "$N3_IP"); N6=$(ifof "$N6_IP")
N3_CIDR=$(cidr "$N3_IP"); N6_CIDR=$(cidr "$N6_IP")
sudo systemctl stop ella 2>/dev/null || true
sudo install -m 0755 /tmp/perf/core /usr/local/bin/ella-core
[ "${FRESH:-0}" = 1 ] && sudo rm -rf /var/lib/ella
sudo mkdir -p /etc/ella /var/lib/ella
sudo tee /etc/ella/core.yaml >/dev/null <<YAML
logging:
  system: {level: "info", output: "file", path: "/var/log/ella.log"}
  audit: {output: "file", path: "/var/log/ella_audit.log"}
db: {path: "/var/lib/ella/ella.db"}
interfaces:
  n2: {address: "$MGMT_IP"}
  n3: {name: "$N3"}
  n6: {name: "$N6"}
  api: {address: "0.0.0.0", port: 5002}
datapath: {attach-mode: "$MODE", max-sessions: 20000}
telemetry: {enabled: false}
YAML
for i in $N3 $N6; do
  max=$(maxq "$i")
  if [ -n "${QUEUES:-}" ]; then q=$QUEUES; elif [ "$MODE" = xdp-native ]; then q=$((max / 2)); else q=$max; fi
  setq "$i" "$q"
  sudo ip link set "$i" mtu 1500 txqueuelen 10000
  sudo ethtool -K "$i" rx-gro-hw off 2>/dev/null || true
  sudo ethtool -G "$i" rx-buf-len 2048 2>/dev/null || true
  sudo ethtool -G "$i" tcp-data-split off 2>/dev/null || true
  rmax=$(ethtool -g "$i" | awk '/maximums/{f=1} f&&/^RX:/{print $2; exit}')
  sudo ethtool -G "$i" rx "$rmax" 2>/dev/null || true
done
sleep 3
if [ "$(basename "$(readlink -f /sys/class/net/$N3/device/driver)")" = ena ]; then
  for p in "$N3 $N3_CIDR $N3_IP" "$N6 $N6_CIDR $N6_IP"; do
    set -- $p
    net=$(python3 -c 'import ipaddress,sys; print(ipaddress.ip_interface(sys.argv[1]).network)' "$2")
    sudo ip route replace "$net" dev "$1" proto kernel scope link src "$3" metric 50
  done
fi
sudo sysctl -qw net.core.netdev_max_backlog=182757 net.ipv4.ip_forward=1 net.core.default_qdisc=pfifo_fast
for i in $N3 $N6; do sudo tc qdisc replace dev "$i" root mq; done
sudo systemctl stop irqbalance 2>/dev/null || true
cpu=0
for irq in $(grep -E "$N3|$N6|gve" /proc/interrupts | awk -F: '{print $1}'); do
  echo $cpu | sudo tee /proc/irq/$irq/smp_affinity_list >/dev/null 2>&1 || true
  cpu=$(( (cpu + 1) % $(nproc) ))
done
sudo tee /etc/systemd/system/ella.service >/dev/null <<UNIT
[Service]
ExecStart=/usr/local/bin/ella-core --config /etc/ella/core.yaml
Restart=no
LimitMEMLOCK=infinity
UNIT
sudo systemctl daemon-reload
sudo systemctl start ella
for _ in $(seq 1 30); do curl -sf localhost:5002/api/v1/metrics >/dev/null && break; sleep 1; done
echo "ella=$(systemctl is-active ella) mode=$MODE cpus=$(nproc) n3=$N3 queues=$(ethtool -l "$N3" | awk '/Current/{f=1} f&&/^(RX|Combined):/&&$2+0>0{print $2; exit}') driver=$(basename "$(readlink -f /sys/class/net/$N3/device/driver)")"
