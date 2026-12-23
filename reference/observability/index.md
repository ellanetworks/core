# Observability

Ella Core supports four observability pillars: Metrics, Logs, Traces, and Profiles.

## 1. Metrics

Ella Core exposes [Prometheus](https://prometheus.io/) metrics to monitor the health of an Ella Core instance.

Please refer to the [metrics API documentation](https://docs.ellanetworks.com/core/reference/api/metrics/index.md) for more information on accessing metrics in Ella Core.

### Default Go metrics

These metrics are used to monitor the health of the Go runtime and garbage collector. These metrics start with the `go_` prefix.

### Custom metrics

These metrics are used to monitor the health of the system and the performance of your private network. These metrics start with the `app_` prefix. The following custom metrics are exposed by Ella Core:

| Metric                                       | Description                                                                                                                                                                                                                      | Type      |
| -------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------- |
| app_connected_radios                         | Number of radios currently connected to Ella Core, labeled by `rat`.                                                                                                                                                             | Gauge     |
| app_signaling_messages_total                 | Total radio signaling messages, labeled by `rat`, `direction`, and `type`.                                                                                                                                                       | Counter   |
| app_nas_messages_total                       | Total NAS messages (EMM and ESM for 4G, 5GMM and 5GSM for 5G), labeled by `rat`, `direction`, and `type`. A message that cannot be read has `type` `Unknown`.                                                                    | Counter   |
| app_registered_subscribers                   | Number of subscribers currently registered in Ella Core, labeled by `rat` and `roaming` (`true` for roamers).                                                                                                                    | Gauge     |
| app_registration_attempts_total              | Total UE registration (5G) and attach/tracking-area-update (4G) attempts, labeled by `rat`, `type`, `result`, and `roaming` (`true` for roamers).                                                                                | Counter   |
| app_sessions                                 | Number of active sessions currently in Ella Core, labeled by `rat` and `roaming` (`true` for roamers).                                                                                                                           | Gauge     |
| app_session_establishment_attempts_total     | Total session establishment attempts, labeled by `rat`, `result`, and `roaming` (`true` for roamers).                                                                                                                            | Counter   |
| app_session_releases_total                   | Total session releases, labeled by `rat` and `reason`.                                                                                                                                                                           | Counter   |
| app_sms_attempts_total                       | Total SMS attempts, labeled by `direction` (`mo`, `mt`) and `result`.                                                                                                                                                            | Counter   |
| app_connected_service_centers                | Number of SMS service centers (SMSCs) connected to this node.                                                                                                                                                                    | Gauge     |
| app_connected_ims_nodes                      | Number of IMS nodes connected to this node, which use it as their HSS or PCRF.                                                                                                                                                   | Gauge     |
| app_diameter_rejected_peers_total            | Diameter peers whose capabilities exchange this node rejected, labeled by `reason` (`not_allowed`: the peer matches no allowed IMS peer while peers are restricted).                                                             | Counter   |
| app_connected_roaming_partners               | Number of roaming partners connected to this node, labeled by `interface`: `n32` (N32-c context established) or `s6a` (Diameter peer open).                                                                                      | Gauge     |
| app_peer_requests_total                      | Requests this node sent to the home network of roaming partners, labeled by `interface` (`n32`, `s6a`) and `result` (`success`, `failure`, `error`, `timeout`).                                                                  | Counter   |
| app_peer_request_duration_seconds            | Duration of requests this node sent to the home network of roaming partners, labeled by `interface`.                                                                                                                             | Histogram |
| app_ims_registered_subscribers               | Number of subscribers currently registered in IMS, across the cluster.                                                                                                                                                           | Gauge     |
| app_ip_addresses_allocated                   | The total number of IP addresses currently allocated to subscribers.                                                                                                                                                             | Gauge     |
| app_ip_addresses                             | The total number of IP addresses available for subscribers.                                                                                                                                                                      | Gauge     |
| app_upf_datapath_forward_total               | Packets the data plane forwarded, labeled by `direction` and `action`.                                                                                                                                                           | Counter   |
| app_upf_datapath_drop_total                  | Packets the data plane did not forward, labeled by `direction` and reason.                                                                                                                                                       | Counter   |
| app_upf_datapath_fib_lookup_total            | FIB lookup outcomes in the data plane labeled by `direction` and `result`.                                                                                                                                                       | Counter   |
| app_upf_bytes_total                          | Total number of bytes transmitted through the data plane, labeled by `direction`. This value includes the Ethernet header.                                                                                                       | Counter   |
| app_upf_session_forwarded_packets_total      | Packets forwarded for sessions, labeled by `direction`, `sst`, `sd`, `dnn`, and `fiveqi` (QCI for 4G sessions).                                                                                                                  | Counter   |
| app_upf_session_forwarded_bytes_total        | Bytes forwarded for sessions, labeled by `direction`, `sst`, `sd`, `dnn`, and `fiveqi`. This value excludes the tunnel and Ethernet headers.                                                                                     | Counter   |
| app_upf_session_dropped_packets_total        | Packets dropped for sessions, labeled by `direction`, `sst`, `sd`, `dnn`, `fiveqi`, and `reason`.                                                                                                                                | Counter   |
| app_upf_radio_forwarded_packets_total        | Packets forwarded for sessions, labeled by `direction` and `radio_id`.                                                                                                                                                           | Counter   |
| app_upf_radio_forwarded_bytes_total          | Bytes forwarded for sessions, labeled by `direction` and `radio_id`. This value excludes the tunnel and Ethernet headers.                                                                                                        | Counter   |
| app_upf_radio_dropped_packets_total          | Packets dropped for sessions, labeled by `direction`, `radio_id`, and `reason`.                                                                                                                                                  | Counter   |
| app_radio_info                               | Radios known to this node or counted by its data plane, labeled by `radio_id` (global RAN node ID) and `radio` (name, empty when the radio is no longer registered). Always 1.                                                   | Gauge     |
| app_radio_signaling_messages_total           | Radio signaling messages, labeled by `radio_id`, `direction`, and `type`. Messages on an association whose radio holds no global RAN node ID are not counted.                                                                    | Counter   |
| app_radio_registration_attempts_total        | UE registration (5G) and attach/tracking-area-update (4G) attempts, labeled by `radio_id` of the radio serving the UE, `type`, and `result`. Attempts with no serving radio holding a global RAN node ID are not counted.        | Counter   |
| app_upf_bpf_map_entries                      | Entries currently installed in a data plane BPF map, labeled by `map`. Divide by `app_upf_bpf_map_max_entries` for a fill ratio.                                                                                                 | Gauge     |
| app_upf_bpf_map_max_entries                  | Capacity of a data plane BPF map, labeled by `map`.                                                                                                                                                                              | Gauge     |
| app_upf_bpf_map_memory_bytes                 | Kernel memory locked by a data plane BPF map, labeled by `map`.                                                                                                                                                                  | Gauge     |
| app_upf_nat_evictions_total                  | Conntrack entries the data plane found evicted under load and re-created, labeled by the `direction`.                                                                                                                            | Counter   |
| app_upf_dl_buffer_capture_attempts_total     | Downlink packets for an idle UE the data plane offered to the buffer, labeled by `result`.                                                                                                                                       | Counter   |
| app_upf_dl_buffer_evictions_total            | Buffered downlink packets discarded before re-injection, labeled by `reason`.                                                                                                                                                    | Counter   |
| app_upf_router_solicitations_discarded_total | Router Solicitations the data plane passed to the RA responder that it discarded without answering, labeled by `reason` (`malformed`, `checksum`, `option_length`, `unspecified_source_lladdr`).                                 | Counter   |
| app_upf_gtpu_fragmentation_total             | GTP-U packets the radio fragmented (uplink) and GTP-U packets sent for fragmentation (downlink), labeled by `direction` and `result`.                                                                                            | Counter   |
| app_upf_ringbuf_events_lost_total            | Events the data plane raised but could not place in a ring buffer, labeled by `map`.                                                                                                                                             | Counter   |
| app_upf_usage_dropped_bytes_total            | Subscriber usage bytes the data plane measured but never recorded, labeled by `reason` (`outcome_unknown`, `shutdown`, `stale_session`, `no_imsi`).                                                                              | Counter   |
| app_upf_sessions_pending_cleanup             | Data plane sessions a failed operation left awaiting teardown, as of the last cleanup retry.                                                                                                                                     | Gauge     |
| app_api_requests_total                       | Total number of HTTP requests by method, endpoint, and status code                                                                                                                                                               | Counter   |
| app_api_request_duration_seconds             | HTTP request duration histogram in seconds                                                                                                                                                                                       | Histogram |
| app_api_authentication_attempts_total        | Total number of authentication attempts by type and result                                                                                                                                                                       | Counter   |
| app_database_storage_bytes                   | The total storage used by the database in bytes. This is the size of the database file on disk.                                                                                                                                  | Gauge     |
| app_database_queries_total                   | Database queries, labeled by `table`, `operation`, and `error_type` (empty on success and for results such as not found, already exists, or a conflict; otherwise the SQLite extended result code, an error class, or `_OTHER`). | Counter   |
| app_database_query_duration_seconds          | Database query duration in seconds, labeled by `table` and `operation`.                                                                                                                                                          | Histogram |
| app_raft_write_bytes_total                   | Replicated write bytes applied through the Raft FSM. Emitted only when clustering is enabled.                                                                                                                                    | Counter   |
| app_radio_events_dropped_total               | Radio events not written to the database because the write buffer was full.                                                                                                                                                      | Counter   |
| app_encryption_node_locked                   | 1 when the node is locked.                                                                                                                                                                                                       | Gauge     |
| app_encryption_key_available                 | 1 when the encryption key is available.                                                                                                                                                                                          | Gauge     |
| app_encryption_undecryptable_reads_total     | Secrets that could not be decrypted.                                                                                                                                                                                             | Counter   |

Note

When clustering is enabled, Ella Core also exports the full [hashicorp/raft](https://github.com/hashicorp/raft) metrics suite (prefix `raft_`).

## 2. Logs

Ella Core produces three types of logs:

- **System Logs**: General operational information about the system.
- **Audit Logs**: Logs of user actions for security and compliance. You can view audit logs and manage their retention via the [API](https://docs.ellanetworks.com/core/reference/api/audit_logs/index.md) and the Web UI.
- **Radio Logs**: Logs related to NGAP (5G) and S1AP (4G) messages. You can view radio logs and manage their retention via the [API](https://docs.ellanetworks.com/core/reference/api/radios/index.md) and the Web UI.

All logs are output in **JSON format** with structured fields for easy parsing and ingestion into log aggregation systems like Loki, Elasticsearch, or Splunk.

For more information on configuring logging in Ella Core, refer to the [Configuration File](https://docs.ellanetworks.com/core/reference/config_file/index.md) documentation.

Note

Ella Core does not assist with log rotation; we recommend using a log rotation tool to manage log files.

## 3. Traces

Ella Core supports distributed tracing using [OpenTelemetry](https://opentelemetry.io/). Traces are exported via [OTLP (gRPC)](https://opentelemetry.io/docs/specs/otlp/) to any compatible backend such as Jaeger, Tempo, or Honeycomb.

Traces are collected for the following components:

- **NGAP/S1AP**: Traces for NGAP (5G) and S1AP (4G) message handling between radios and Ella Core.
- **Diameter**: Traces for Diameter requests sent and received, continued across peers.
- **API**: Traces for HTTP requests to the REST API, except `/api/v1/livez` and `/api/v1/readyz`.
- **Cluster**: Traces for requests forwarded between nodes in a high-availability deployment.
- **Database**: Traces for database queries, following the [OpenTelemetry database semantic conventions](https://opentelemetry.io/docs/specs/semconv/db/database-spans/).

For more information on configuring tracing in Ella Core, refer to the [Configuration File](https://docs.ellanetworks.com/core/reference/config_file/index.md) documentation.

### RAN Trace Correlation

When tracing is enabled, Ella Core sends each UE's 3GPP trace identifier to the radio in the NGAP or S1AP Trace Activation IE. A radio that uses this identifier for its own spans joins Ella Core's trace for the UE.

| Item                               | Value                                                  |
| ---------------------------------- | ------------------------------------------------------ |
| OpenTelemetry trace ID             | 8 octets `0x00` ‖ NG-RAN / E-UTRAN Trace ID (8 octets) |
| Trace Collection Entity IP Address | N2 interface address                                   |

## 4. Profiles

Ella Core exposes the [http/pprof](https://pkg.go.dev/net/http/pprof) API for CPU and memory profiling analysis. This allows users to collect and analyze profiles of Ella Core using visualization tools like [pprof](https://pkg.go.dev/net/http/pprof) or [pyroscope](https://grafana.com/oss/pyroscope/).

For more information on accessing the pprof API in Ella Core, refer to the [pprof API documentation](https://docs.ellanetworks.com/core/reference/api/pprof/index.md).

## Alert Rules

Ella Core ships with pre-configured [Grafana alert rules](https://github.com/ellanetworks/core/tree/main/observability/grafana/alerting/alerts.yml) that detect the most important failure scenarios.

### Network Health

#### No Radios Connected

Critical. No radios connected for 2 minutes.

Check that the radio is powered on, reachable from the core, and configured with this core's address and PLMN.

#### High Registration Failure Rate

Critical. More than 10% of registration attempts rejected over 5 minutes.

Break down `app_registration_attempts_total` by `result`, then check the subscriber's credentials, profile, and policy.

#### High PDU Session Failure Rate

Critical. More than 10% of session establishments rejected over 5 minutes.

Break down `app_session_establishment_attempts_total` by `result`, then check the subscriber's policy, its data network, and the IP pool.

#### IP Address Pool Near Exhaustion

Warning. More than 90% of the data network IP pool is allocated.

Enlarge the data network's IP pool, or remove subscribers that no longer need addresses. New PDU sessions fail once the pool is full.

### Data Plane Health

#### High Data Plane Packet Drop Rate

Warning. More than 10 packets/s dropped by the data plane for 5 minutes.

Break down `app_upf_datapath_drop_total` by `reason` and `direction` to localise the drop.

#### No Data Plane Traffic

Critical. Radios connected but zero uplink and downlink throughput for 10 minutes.

Confirm a subscriber is actually sending traffic, then check the data network and route configuration.

#### Data Plane Aborted Actions Detected

Critical. Any drop with an `internal_` reason for 2 minutes.

An `internal_` reason means Ella Core's data plane failed rather than dropping traffic by policy. Break down `app_upf_datapath_drop_total` by `reason` and report it.

#### Flow Reports Being Dropped

Warning. Any flow report dropped in the last 5 minutes.

Data usage reporting is incomplete while this persists. Shorten the flow report retention policy, or report this if it continues at normal traffic levels.

#### Data Plane Sessions Awaiting Cleanup

Warning. Data plane sessions have awaited teardown for 15 minutes.

A failed session operation left these sessions holding data plane resources, and Ella Core retries their teardown in the background. Check the logs for `session cleanup retry failed`, and report the error if it persists. Each one reduces the capacity left for new sessions.

### API Health

#### High API Error Rate

Warning. More than 5% of API responses are 5xx over 5 minutes.

Break down `app_api_requests_total` by `endpoint` and `status` to identify the failing endpoint.

#### High API Latency (P99)

Warning. P99 API response time exceeds 2 seconds over 5 minutes.

Check database query latency and CPU usage on the Deep Dive dashboard.

#### Authentication Failure Spike

Warning. More than 25% of API authentication attempts fail over 5 minutes.

Review the audit log to identify the source and whether the credentials are still valid.

### Infrastructure Health

#### Instance Down

Critical. The scrape target is unreachable for more than 20% of the last 10 minutes.

Check that the Ella Core process is running and reachable from the metrics collector. Note that this only proves the collector can reach the core, not that radios can.

#### High Memory Usage

Warning. Resident memory is forecast to exceed 1 GiB within 48 hours, based on the last 6 hours of growth, sustained for 30 minutes.

Compare heap profiles in Pyroscope to find what is retaining memory. Tune the 1 GiB ceiling to your deployment size, and the 48 hour horizon to how much warning you want.

#### High Goroutine Count

Warning. Goroutine count is forecast to exceed 10,000 within 48 hours, based on the last hour of growth, sustained for 30 minutes.

This indicates a resource leak in Ella Core. Capture a goroutine profile from Pyroscope and report it.

#### High Database Error Rate

Warning. More than 5% of database queries fail over 5 minutes, while the node runs more than one query per second. Raft leadership errors during an election do not count.

Break down `app_database_queries_total` by `table`, `operation`, and `error_type` to identify the failing queries.

#### High Database Query Latency (P99)

Warning. P99 database query latency exceeds 500ms over 5 minutes.

Check the database size and the query rate on the Deep Dive dashboard.

#### Large Database Size

Warning. Database file exceeds 1 GiB for 10 minutes.

Shorten the retention policy for network logs, audit logs, or flow reports.

## Dashboards

Ella Core ships with [Grafana](https://grafana.com/) dashboards that you can import using the Dashboard IDs provided below.

### Network Health

This dashboard uses Prometheus metrics to provide real-time visibility into your mobile private network.

Grafana dashboard for Network Health.

- Data Sources: Prometheus
- Dashboard ID: 24751
- View online: [grafana.com/grafana/dashboards/24751/](https://grafana.com/grafana/dashboards/24751/)

### Deep Dive (for developers)

This dashboard uses metrics, logs, traces, and profiles to provide deep insights into the internal workings of Ella Core. It is intended for developers and advanced users who want to understand the performance and internal behavior of Ella Core. We recommend running Grafana Alloy to collect all signals ([example configuration file](https://github.com/ellanetworks/core/tree/main/observability/alloy)). A complete [example observability stack](https://github.com/ellanetworks/core/tree/main/observability) (Grafana, Mimir, Loki, Tempo, Pyroscope) is provided as a Docker Compose setup.

Grafana dashboard for Deep Dive.

- Data Sources: Mimir, Loki, Tempo, Pyroscope
- Dashboard ID: 24770
- View online: [grafana.com/grafana/dashboards/24770/](https://grafana.com/grafana/dashboards/24770/)
