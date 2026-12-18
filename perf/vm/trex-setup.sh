#!/usr/bin/env bash
set -euo pipefail
: "${N3_IP:?}" "${N6_IP:?}" "${N3_GW:?}" "${N6_GW:?}" "${GNB_IPS:?}"
TREX=/opt/v3.08
sudo install -m 0755 /tmp/perf/core-tester /usr/local/bin/core-tester
for ip in $GNB_IPS; do sudo ip addr replace "$ip/32" dev lo; done
ifof() { ip -4 -br a | awk -v a="$1" 'index($3,a"/")==1{print $1}'; }
pci_of() { basename "$(readlink -f "/sys/class/net/$1/device")"; }
if [ -n "$(ifof "$N3_IP")" ]; then
  N3=$(ifof "$N3_IP"); N6=$(ifof "$N6_IP")
  P3=$(pci_of "$N3"); P6=$(pci_of "$N6")
  DRIVER=$(basename "$(readlink -f "/sys/class/net/$N3/device/driver")")
  echo "$P3 $P6 $DRIVER" | sudo tee /etc/trex-ports >/dev/null
fi
read -r P3 P6 DRIVER < /etc/trex-ports
threads=$(seq -s, 2 $(( $(nproc) - 1 )))
sudo tee /etc/trex_cfg.yaml >/dev/null <<YAML
- version: 2
  interfaces: ["${P3#0000:}", "${P6#0000:}"]
  port_limit: 2
  rx_desc: 4096
  tx_desc: 4096
  port_info:
    - ip: $N3_IP
      default_gw: $N3_GW
    - ip: $N6_IP
      default_gw: $N6_GW
  platform:
    master_thread_id: 0
    latency_thread_id: 1
    dual_if:
      - socket: 0
        threads: [$threads]
  memory:
    mbuf_64: 409600
    mbuf_128: 409600
    mbuf_256: 204800
    mbuf_512: 204800
    mbuf_1024: 204800
    mbuf_2048: 600000
    mbuf_4096: 20000
    traffic_mbuf_64: 409600
    traffic_mbuf_128: 409600
    traffic_mbuf_256: 204800
    traffic_mbuf_512: 204800
    traffic_mbuf_1024: 204800
    traffic_mbuf_2048: 204800
    dp_flows: 1048576
YAML
for p in "$P3" "$P6"; do
  n=$(ls "/sys/bus/pci/devices/$p/net" 2>/dev/null || true)
  [ -n "$n" ] && sudo ip link set "$n" down
done
if [ "$DRIVER" = ena ]; then
  lsmod | grep -q '^igb_uio ' || { sudo modprobe uio; sudo insmod /opt/igb_uio.ko wc_activate=1; }
  BIND=igb_uio
else
  sudo modprobe vfio-pci
  echo 1 | sudo tee /sys/module/vfio/parameters/enable_unsafe_noiommu_mode >/dev/null
  BIND=vfio-pci
fi
cd "$TREX" && sudo ./dpdk_nic_bind.py -b "$BIND" "$P3" "$P6" >/dev/null
echo "trex ports: $P3 $P6 driver=$DRIVER bound=$BIND"
