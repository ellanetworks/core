#!/usr/bin/env bash
ifof() { ip -4 -o addr show | awk -v a="$1" 'index($4,a"/")==1{print $2}'; }
N3=$(ifof "$N3_IP"); N6=$(ifof "$N6_IP")
m=$(curl -s localhost:5002/api/v1/metrics)
drops=$(echo "$m" | awk '$1 ~ /^app_upf_datapath_drop_total/ {s+=$2} END{printf "%d", s}')
read -r cpu idle <<<"$(awk '$1=="cpu"{printf "%d %d", $4+$7+$8, $5+$6}' /proc/stat)"
ncpu=$(nproc)
sum() { echo "$2" | awk -v k="$1" '$1 ~ k {s+=$2} END{printf "%d", s}'; }
one() { echo "$2" | awk -v k="$1:" '$1==k{s=$2} END{printf "%d", s}'; }
counts() {
  local s; s=$(ethtool -S "$1")
  if echo "$s" | grep -q '^ *queue_0_rx_cnt:'; then
    echo "$(sum '^queue_[0-9]+_rx_cnt:$' "$s") $(sum '^queue_[0-9]+_(xdp_)?tx_cnt:$' "$s")"
  else
    echo "$(( $(one rx_packets "$s") + $(sum '^rx_xdp_(redirect|tx|drop|aborted)\[[0-9]+\]:$' "$s") )) $(one tx_packets "$s")"
  fi
}
read -r n3rx n3tx <<<"$(counts "$N3")"
read -r n6rx n6tx <<<"$(counts "$N6")"
echo "{\"n3_rx\":$n3rx,\"n3_tx\":$n3tx,\"n6_rx\":$n6rx,\"n6_tx\":$n6tx,\"ella_drops\":$drops,\"cpu_busy_jiffies\":$cpu,\"cpu_idle_jiffies\":$idle,\"ncpu\":$ncpu}"
