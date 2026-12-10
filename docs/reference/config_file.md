---
description: Reference outlining configuration options.
---

# Configuration File

Ella is configured using a yaml formatted file.

Start Ella core with the `--config` flag to specify the path to the configuration file.

## Parameters

- `mode` (optional): `all-in-one` (default), `control-plane` or `user-plane`. A standalone `user-plane` host uses N3/N6 and does not require a database, N2 or API configuration.
- `upf-link` (object, required in `control-plane` and `user-plane` modes, optional in `all-in-one`): Links between cores and [standalone UPFs](../how_to/deploy_standalone_upfs.md).
    - On a core (`mode: all-in-one` or `mode: control-plane`:
        - `listen` (string): The `host:port` workers register on.
        - `disconnected-limit` (duration, optional): How long a worker keeps forwarding this core's sessions after losing contact with it. Default `5m`.
        - `allowed-upfs` (list of strings, optional): Worker names this core accepts and connects to. Default: any enrolled worker.
    - On a worker (`mode: user-plane`):
        - `cores` (list of strings): Core enrollment addresses (`host:port`). The worker registers with the first that answers.
        - `listen` (string): The `host:port` of the worker's control listener, which cores connect to.
        - `advertise-address` (string, optional): The `host:port` cores dial. Defaults to `listen`; required when `listen` uses a wildcard address such as `0.0.0.0`.
        - `token-file` (string, optional): File holding the enrollment token for first startup. The `-upf-token-file` flag takes precedence.
        - `state-dir` (string, optional): Directory for the worker's key and trusted core keys. Default `/var/lib/ella-core/upf`, or `$SNAP_COMMON/upf` in the snap.
        - `n3-external-address` (string, optional): The N3 address advertised to radios, when it differs from the interface address.
        - `metrics-listen` (string, optional): `host:port` for an HTTP Prometheus endpoint at `/api/v1/metrics`.
- `logging` (object): The logging configuration.
    - `system` (object): The system logging configuration.
        - `level` (string): The log level. Options are `debug`, `info`, `warn`, `error`, and `fatal`.
        - `output` (string): The output for the logs. Options are `stdout` and `file`.
        - `path` (string): The path to the log file. Only used if the output is set to `file`.
    - `audit` (object): The audit logging configuration.
        - `output` (string): The output for the logs. Options are `stdout` and `file`.
        - `path` (string): The path to the log file. Only used if the output is set to `file`.
- `db` (object): The database configuration.
    - `path` (string): The path to the SQLite database file.
- `interfaces` (object): The network interfaces configuration.
    - `n2` (object): The configuration for the n2 interface (N2 in 5G, S1-MME in 4G). This is the SCTP control-plane interface towards radios.
        - `name` (string): The name of the network interface to listen on (optional: either name or address must be provided). When set, the server binds to all IP addresses configured on this interface.
        - `address` (string): The IP address to listen on (optional: either name or address must be provided). When set, the server binds to this specific address.
        - `ngap-port` (int, optional): The SCTP port for the 5G N2 / NGAP listener. Default `38412`.
        - `s1ap-port` (int, optional): The SCTP port for the 4G S1-MME / S1AP listener. Default `36412`.
        - `port` (int, optional): Deprecated alias for `ngap-port`. Cannot be set together with `ngap-port`.
    - `n3` (object): The configuration for the n3 interface (N3 in 5G, S1-U in 4G). This is the user plane interface towards radios.
        - `name` (string): The name of the network interface (optional: either name or address must be provided).
        - `address` (string): The address to listen on (optional: either name or address must be provided).
    - `n6` (object): The configuration for the n6 interface (N6 in 5G, SGi in 4G). This interface should be connected to the internet. It carries the `default` network instance.
        - `name` (string): The name of the network interface.
    - `network-instances` (list, optional): Additional N6 network instances, each with its own interface. Sessions use the network instance set in the `network_instance` field of their slice and data network (see [Slices](api/slices.md#list-the-data-networks-of-a-slice)).
        - `name` (string): The network instance name. `default` is reserved for `interfaces.n6`.
        - `n6` (object): The N6 interface of the network instance.
            - `name` (string): The name of the network interface. It can be a VLAN or a veth, in any VRF, but not the n3 or n6 interface or the interface of another network instance. It must exist when Ella Core starts.
    - `api` (object): The configuration for the api interface.
        - `name` (string): The name of the network interface to listen on (optional: either name or address must be provided). When set, the server listens on all addresses (`0.0.0.0`) but uses `SO_BINDTODEVICE` to restrict incoming traffic to this interface. Use this when you want to bind to a device without pinning to a specific IP address.
        - `address` (string): The IP address to listen on (optional: either name or address must be provided). When set, the server binds to this specific address.
        - `port` (int): The port to listen on.
        - `tls` (object): The TLS configuration (optional).
            - `cert` (string): The path to the TLS certificate file (optional).
            - `key` (string): The path to the TLS key file (optional).
    - `diameter` (object, optional): The configuration for the Diameter interface.
        - `name` (string): The name of the network interface to listen on (optional: either name or address must be provided).
        - `address` (string): The IP address to listen on (optional: either name or address must be provided).
        - `port` (int, optional): The port to listen on. Default `3868`.
    - `n32` (object, optional): The configuration for the N32 interface, towards the SEPPs of roaming partners.
        - `name` (string): The name of the network interface to listen on (optional: either name or address must be provided).
        - `address` (string): The IP address to listen on (optional: either name or address must be provided).
        - `port` (int, optional): The port to listen on. Default `443`.
- `datapath` (object): The datapath configuration (optional). When omitted, the datapath attaches at the XDP hook in driver mode where the network interface supports it, and at the TCX hook otherwise.
    - `attach-mode` (string): The kernel hook the datapath attaches to (optional): `xdp-native`, `tcx`, or `xdp-generic`. See [the eBPF attach mode explanation](../explanation/user_plane_packet_processing_with_ebpf.md).
    - `max-sessions` (int): The maximum number of concurrent PDU sessions (optional): `1` to `508400`. Default `2000`. See [system requirements](system_reqs.md).
- `xdp` (object, deprecated): Replaced by `datapath`. `xdp.attach-mode` cannot be set together with `datapath.attach-mode`.
    - `attach-mode` (string): `native` is equivalent to `datapath.attach-mode: xdp-native`, `generic` to `xdp-generic`.
- `telemetry` (object): The telemetry configuration.
    - `enabled` (boolean): Whether telemetry is enabled or not. Default is `false`.
    - `otlp-endpoint` (string): The endpoint for the OpenTelemetry Protocol (OTLP) collector.
- `cluster` (object): Clustering configuration for high-availability deployments. See [Clustering](#clustering).
    - `enabled` (boolean): Enables HA mode. When `false`, Ella Core runs standalone.
    - `node-id` (int, 1–63, optional, **deprecated**): Node identity. Deprecated, the node ID is now generated automatically.
    - `bind-address` (string): `host:port` the cluster listener binds to. Carries Raft consensus and cluster HTTP over mTLS.
    - `advertise-address` (string, optional): `host:port` peers use to reach this node. Host may be an IP or DNS name. Defaults to `bind-address`.
    - `peers` (list of strings, optional, **deprecated**): `host:port` seed addresses. Deprecated, use the API or UI instead.
    - `join-token` (string, optional, **deprecated**): Single-use token minted on the cluster leader. Deprecated, use the API or UI instead.
    - `initial-suffrage` (string, optional, **deprecated**): `voter` or `nonvoter`. Defaults to `voter`. Deprecated, use the API or UI instead.
    - `join-timeout` (duration string, optional): How long a joining node keeps trying to reach a formed peer before it gives up and exits. Defaults to `2m`.
    - `propose-timeout` (duration string, optional): Maximum wait for a Raft commit before the API returns 503.
    - `snapshot-interval` (duration string, optional): Minimum interval between automatic Raft snapshots.
    - `snapshot-threshold` (int, optional): Minimum number of applied log entries between automatic snapshots.
    - `trailing-logs` (int, optional): Number of Raft log entries retained after a snapshot, so a lagging follower can catch up by log replay instead of a full snapshot install. Defaults to the Raft library's default, currently `10240`.
- `encryption` (object, optional): [Encryption at rest](../explanation/encryption_at_rest.md).
    - `key` (object, optional): The encryption key. Default: a key file next to the database.
        - `type` (string, optional): `file` or `pkcs11`. Default `file`.
        - `file` (object, optional): With `type: file`.
            - `path` (string, optional): The path to the key file: one line of base64, of at least 32 bytes. Created when absent. Default `encryption.key` in the database's directory.
        - `pkcs11` (object): With `type: pkcs11`. The key is on an HSM. Not available on the snap. See [Use an HSM](../how_to/use_an_hsm.md).
            - `library` (string): The absolute path to the HSM's PKCS#11 library.
            - `token-label` (string): The label of the token. Either `token-label` or `slot` must be set.
            - `slot` (int): The slot number. Either `token-label` or `slot` must be set.
            - `pin-file` (string): The path to a file holding the user PIN, on one line.
            - `key-label` (string): The label of the key.
            - `mechanism` (string): `aes-gcm`, for an AES-256 key with a check value, or `rsa-oaep`, for an RSA key of 3072 bits or more, with SHA-256. See the [validated HSMs](system_reqs.md#hsms).
    - `previous-key` (object, optional): The key being replaced, while [changing the encryption key](../how_to/change_the_encryption_key.md), or the key of a backup to restore. Same fields as `key`. Must differ from `key`.

The key file, the `pin-file`, the `previous-key` file and the TLS keys must be mode `0600` or stricter when owned by the user running Ella Core, `0640` or stricter when owned by root. Ella Core refuses to start otherwise.

!!! note
    When you use the Ella Core snap, the configuration file is located at `/var/snap/ella-core/common/core.yaml`. After modifying the configuration file, restart Ella Core with `sudo snap restart ella-core.cored` for the changes to take effect.

## Example

```yaml
logging:
  system:
    level: "info"
    output: "stdout"
  audit:
    output: "file"
    path: "/var/log/ella_system.log"
db:
  path: "/var/lib/ella-core/ella.db"
interfaces:
  n2:
    address: "22.22.22.2"
  n3:
    name: "ens5"
  n6:
    name: "ens3"
  api:
    address: "0.0.0.0"
    port: 5002
    tls:
      cert: "/etc/ella/cert.pem"
      key: "/etc/ella/key.pem"
datapath:
  attach-mode: "xdp-native"
  max-sessions: 2000
telemetry:
  enabled: true
  otlp-endpoint: "localhost:4317"
```

## Clustering

Enable clustering on each node to deploy Ella Core in a high-availability configuration. See [Deploy a High Availability Cluster](../how_to/deploy_ha_cluster.md) for the walkthrough.

```yaml
cluster:
  bind-address: "10.0.0.1:7000"
```
