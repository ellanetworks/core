# Ella Core throughput benchmark

Measures how much user-plane traffic Ella Core forwards on cloud VMs: one Ella Core VM, one or more TRex traffic generator VMs, 10,000 registered UEs, GTP-U uplink and plain-IP downlink at fixed rates.

## Layout

| Path | Contents |
|---|---|
| `gcp/`, `aws/` | Terraform: networks, VMs, UE pool route. Same outputs on both clouds. |
| `vm/` | Scripts that run on the VMs |
| `provision/` | Configures Ella Core (operator, slice, data network, policy, subscribers) |
| `run.sh` | Builds binaries, sets up the VMs, runs sweeps |

## Prerequisites

- Terraform 1.5+, Go, an SSH key pair
- GCP: `gcloud auth application-default login`, about 180 vCPUs of C3 quota for two `c3-highcpu-88`
- AWS: CLI credentials, 352 vCPUs of on-demand standard quota for the defaults (`c7gn.16xlarge` and three `c6in.24xlarge`)

## Run

```sh
cd perf/gcp
terraform init
terraform apply -var project=<project> -var "ssh_public_key=$(cat ~/.ssh/id_ed25519.pub)"
cd ..
CLOUD=gcp ./run.sh setup xdp-native
CLOUD=gcp ./run.sh sweep 1456 2e6 3e6 4e6
CLOUD=gcp ./run.sh sweep 64 3e6 4e6 5e6 6e6
CLOUD=gcp ./run.sh mode tcx
CLOUD=gcp ./run.sh sweep 64 3e6 4e6 5e6 6e6
cd gcp && terraform destroy -var project=<project> -var "ssh_public_key=$(cat ~/.ssh/id_ed25519.pub)"
```

For AWS, use `perf/aws` with `-var ssh_cidr=<your-ip>/32` and `CLOUD=aws`.

| AWS variable | Default |
|---|---|
| `ella_instance_type` | `c7gn.16xlarge` |
| `ella_arch` | `arm64`; Ella Core is built on the Ella Core VM |
| `trex_instance_type` | `c6in.24xlarge` |
| `trex_count` | `3` |
| `gnbs` | `32`, split across generators |
| `placement_group` | `true`; set `false` when capacity is short |

| Command | Effect |
|---|---|
| `setup <xdp-native\|tcx>` | Build, install Ella Core, provision, register UEs, start TRex |
| `mode <xdp-native\|tcx>` | Restart Ella Core in another attach mode and register UEs again |
| `sweep <size> <pps>...` | One trial per rate, packets per second per direction, across all generators |
| `ssh <ella\|trexN> [cmd]` | Shell on a VM |

| Variable | Default |
|---|---|
| `UES` | `10000` |
| `TREX_CORES` | `16` |
| `QUEUES` | half the NIC maximum for XDP, all for TCX |
| `TRIAL` | `10` (seconds) |
| `STREAM_UES` | `4096` UEs carrying traffic, split across generators |
| `DIRECTION` | `both`, `uplink` or `downlink` |
| `SSH_KEY` | `~/.ssh/id_ed25519` |

## Pass criteria

A trial passes when both hold:

- Ella Core loss < 0.01%: NIC received minus NIC sent, per direction, on the Ella Core VM.
- Pre-Ella Core miss < 0.1%: generator sent minus Ella Core NIC received. Catches drops in the NIC before Ella Core counts them.

Rates use measured wall-clock time. `Ella cores` is wall time minus idle time, summed over all vCPUs of the Ella Core VM.

## Reference results

Ella Core on `c3-highcpu-88`, Tier_1 networking, GCP us-central1, December 2026.

| Traffic | Mode | Per direction | Ella cores | Limit |
|---|---|---|---|---|
| 1456 B | TCX | 4.1 Mpps, 48.5 Gbps | 4.2 | VM egress cap (100 Gbps) |
| 1456 B | XDP | 4.1 Mpps, 48.5 Gbps, 0.004–0.4% loss | 1.6 | VM egress cap (100 Gbps) |
| 64 B | TCX | 5.5 Mpps | | GCP virtual NIC |
| 64 B | XDP | 4.2 Mpps, 0.01–0.02% loss | | GCP virtual NIC |
| 1456 B, downlink only | TCX | 4.9 Mpps, 58 Gbps | 3.2 | GCP virtual NIC receive |
| 1456 B, downlink only | XDP | 5.5 Mpps out, 30% loss | 3 | gVNIC XDP transmit queues (`tx_xdp_xmit_errors`) |

One saturated core forwards about 0.6–0.7 Mpps, in both modes and on both clouds.

## Platform notes

- GCP: native XDP works only on C3 (gVNIC DQO-RDA queue format). On N2 it attaches but downlink fails; on N4 redirect is unsupported. Use TCX elsewhere.
- GCP: XDP uses at most half the NIC queues, so TCX can outperform it on small packets.
- AWS: TRex on ENA needs `igb_uio` with write-combining, which `vm/trex-setup.sh` loads. Without it the generator sends about 2 Mpps per port.
- AWS: one generator sends about 9 Mpps; use several for more.
- AWS: a flow is capped at 10 Gbps in a cluster placement group, 5 Gbps outside one.
- AWS: `bw_*_allowance_exceeded` and `pps_allowance_exceeded` in `ethtool -S` show when AWS throttles a run.
