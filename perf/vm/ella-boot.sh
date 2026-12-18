#!/usr/bin/env bash
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq sysstat curl python3 ethtool
touch /var/lib/perf-boot-done
