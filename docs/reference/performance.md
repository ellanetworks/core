---
description: Reference for performance results - data plane throughput, CPU, latency, and session support.
---

# Performance

This reference document contains performance test results of Ella Core, covering data plane throughput, CPU usage, latency, and session support.

## Results

### Throughput by packet size

The following table outlines Ella Core's lossless uplink throughput for different packet sizes:

| Packet size (B) | Throughput (Mpps) | Throughput (Gbps) | CPU (cores) |
| --------------- | ----------------- | ----------------- | ----------- |
| 64              | 19.8              | 10.1              | 1.1         |
| 512             | 19.8              | 80.9              | 1.5         |
| 1456            | 19.8              | 230               | 1.7         |

/// table-caption | <
Lossless uplink throughput by packet size, `tcx`, `c8gn.24xlarge`
///

The packet size is the Ethernet frame sent by the traffic generator, including GTP encapsulation for uplink.

### Throughput by direction

The following table outlines Ella Core's lossless throughput for uplink, downlink, and both directions at once:

| Direction       | Throughput (Gbps) | CPU (cores) |
| --------------- | ----------------- | ----------- |
| Uplink          | 230               | 2.0         |
| Downlink        | 138               | 1.9         |
| Both directions | 230 (115 + 115)   | 7.1         |

/// table-caption | <
Lossless throughput by direction, 1456 B packets, `tcx`, `c8gn.24xlarge`
///

### Attach modes

The following table compares the lossless throughput of the `tcx` and `xdp-native` attach modes:

| Direction       | `tcx` (Gbps) | `tcx` CPU (cores) | `xdp-native` (Gbps) | `xdp-native` CPU (cores) |
| --------------- | ------------ | ----------------- | ------------------- | ------------------------ |
| Uplink          | 230          | 2.0               | 46                  | 0.4                      |
| Downlink        | 138          | 1.9               | 127                 | 2.7                      |
| Both directions | 230          | 7.1               | 92                  | 1.1                      |

/// table-caption | <
Lossless throughput by attach mode, 1456 B packets, `c8gn.24xlarge`
///

On AWS, `xdp-native` gets half of the NIC queues.

### Latency

The following table outlines Ella Core's user plane latency at different throughputs:

| Throughput (Gbps) | Average (µs) | p99 (µs) | Max (µs) |
| ----------------- | ------------ | -------- | -------- |
| 2.5               | 143          | 200      | 380      |
| 46                | 117          | 200      | 1774     |
| 92                | 99           | 200      | 985      |
| 139               | 83           | 100      | 299      |
| 185               | 88           | 100      | 411      |
| 231               | 100          | 100      | 367      |

/// table-caption | <
One-way user plane latency, both directions, 1456 B packets, `tcx`, `c8gn.24xlarge`
///

The value is the one-way latency from the traffic generator, through Ella Core, back to the traffic generator, including the network.

### Session support

Ella Core was tested with **10,000 subscribers**, each with an active PDU session, across 32 simulated gNBs.

## Methodology

The following table outlines the test environment and parameters:

| Component           | Value                                                    |
| ------------------- | -------------------------------------------------------- |
| Ella Core version   | v1.25                                                    |
| Cloud               | AWS, us-east-1                                           |
| Ella Core VM        | `c8gn.24xlarge`, 96 vCPU, arm64, 300 Gbps, 128 ENA queues per interface |
| OS                  | Ubuntu 24.04 LTS                                         |
| Traffic generator   | [TRex](https://trex-tgn.cisco.com) v3.08 on 4 × `c8in.24xlarge` |
| RAN simulator       | `core-tester`, 32 gNBs                                   |
| Subscribers         | 10,000 registered, 4,096 carrying traffic                |
| Trial duration      | 10 seconds                                               |
| Pass criteria       | < 0.01% loss in Ella Core, < 0.1% loss before Ella Core  |

The Terraform plans and test scripts are in [`perf/`](https://github.com/ellanetworks/core/tree/main/perf).
