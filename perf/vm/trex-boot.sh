#!/usr/bin/env bash
set -euo pipefail
TREX_VERSION=v3.08
TREX_SHA256=d2ac73627906c4ce01127c1c6954464fab373463966ea9592509446e74972b5f
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq python3 pciutils libpcap0.8t64 sysstat ethtool curl git build-essential "linux-headers-$(uname -r)"
if [ ! -d /opt/$TREX_VERSION ]; then
  curl -fsSLk -o /opt/trex.tgz https://trex-tgn.cisco.com/trex/release/$TREX_VERSION.tar.gz
  echo "$TREX_SHA256  /opt/trex.tgz" | sha256sum -c -
  tar xzf /opt/trex.tgz -C /opt
fi
if [ -d /sys/bus/pci/drivers/ena ]; then
  if [ ! -f /opt/igb_uio.ko ]; then
    rm -rf /opt/dpdk-kmods
    git clone -q https://dpdk.org/git/dpdk-kmods /opt/dpdk-kmods
    make -s -C /opt/dpdk-kmods/linux/igb_uio
    cp /opt/dpdk-kmods/linux/igb_uio/igb_uio.ko /opt/igb_uio.ko
  fi
fi
echo 8192 > /sys/kernel/mm/hugepages/hugepages-2048kB/nr_hugepages
touch /var/lib/perf-boot-done
