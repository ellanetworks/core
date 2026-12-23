# System Requirements

Ella Core runs on major Linux distributions including **Ubuntu**, **Ubuntu Core**, **Debian**, and **Arch Linux** (kernel 6.8 or later, with the `sctp` module available). It supports **amd64** and **arm64** architectures.

|             | 1,000 sessions   | 100,000 sessions |
| ----------- | ---------------- | ---------------- |
| **CPU**     | 1 core           | 4 cores          |
| **Memory**  | 1 GB RAM         | 8 GB RAM         |
| **Storage** | 10 GB disk space | 1 TB disk space  |

See [connectivity reference](https://docs.ellanetworks.com/core/reference/connectivity/index.md) for network interface requirements and configuration.

## Kubernetes

Ella Core should work on most Kubernetes distributions. It has been validated on **EKS**, **GKE**, **RKE2**, and **kind**, and is [certified for **Red Hat OpenShift**](https://catalog.redhat.com/en/software/container-stacks/detail/6b06c60a1d68b0232005a9c2).

| Requirement           | Value                                                                                                                                                                                                                                                                                                                                          |
| --------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Nodes**             | Meet the host requirements above                                                                                                                                                                                                                                                                                                               |
| **RAN network**       | Radios reach the pod's N2/N3 address directly. The Helm chart uses [Multus](https://github.com/k8snetworkplumbingwg/multus-cni) with the `macvlan`, `static`, and `tuning` [CNI plugins](https://github.com/containernetworking/plugins). The `tuning` plugin must be allowed to set `net.ipv4.ip_forward` and `net.ipv6.conf.all.forwarding`. |
| **Pod Security**      | `privileged`                                                                                                                                                                                                                                                                                                                                   |
| **Capabilities**      | `NET_ADMIN`, `NET_RAW`, `NET_BIND_SERVICE`, `BPF`, `PERFMON`, `SYS_RESOURCE`                                                                                                                                                                                                                                                                   |
| **Storage**           | A default StorageClass with `ReadWriteOnce` volumes, one per pod                                                                                                                                                                                                                                                                               |
| **High availability** | Three nodes                                                                                                                                                                                                                                                                                                                                    |

## HSMs

Ella Core should work with most PKCS#11 HSMs. It has been validated on:

| HSM                       | Mode | Mechanisms            |
| ------------------------- | ---- | --------------------- |
| **AWS CloudHSM**          | FIPS | `aes-gcm`, `rsa-oaep` |
| **Google Cloud HSM**      | —    | `rsa-oaep`            |
| **Thales Luna Cloud HSM** | FIPS | `aes-gcm`, `rsa-oaep` |
| **YubiHSM 2**             | —    | `rsa-oaep`            |
| **SoftHSM**               | —    | `aes-gcm`             |
