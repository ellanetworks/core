---
description: Add user-plane capacity to Ella Core with standalone UPF workers that do not join the database or the HA cluster.
---

## Prerequisites

- A working Ella Core deployment (single node or [HA cluster](deploy_ha_cluster.md)).
- A worker host meeting the standard [system requirements](../reference/system_reqs.md), with the N3 and N6 interfaces it will serve.
- Network reachability:
    - each worker can reach the enrollment port of at least one core (`upf-link.listen` on the core);
    - every core that should use the worker can reach the worker's control port (`upf-link.listen` on the worker);
    - radios can reach the worker's advertised N3 address, and the worker has outbound N6 routing.

## 1. Enable UPF links on the cores

Add an `upf-link` block to each core nodes:

```yaml
upf-link:
  listen: 0.0.0.0:9443
  disconnected-limit: 5m
```

`listen` is the enrollment port that workers register on. `disconnected-limit` is how long a worker keeps forwarding a core's sessions after losing contact with it.

To disable the local UPF on a core node, set the mode to `control-plane`.

## 2. Invite the worker

Sign in to a core as an Admin and open **Integrations → UPFs → Add UPF**. Enter the worker's name, for example `factory-1`, and click **Add**.

The token is shown once. Send it to the worker administrator through a private channel. It expires after 15 minutes and can be redeemed once across the cluster.

## 3. Configure and start the worker

```yaml
mode: user-plane
logging:
  system: {level: info, output: stdout}
  audit: {output: stdout}
interfaces:
  n3: {name: ran0}
  n6: {name: lan0}
  network-instances:
    - name: factory
      n6: {name: lan0.120}
upf-link:
  cores: ["192.0.2.10:9443", "192.0.2.11:9443"]
  listen: 0.0.0.0:9444
  advertise-address: 192.0.2.40:9444
  # n3-external-address: 198.51.100.40   # only if radios reach N3 through NAT
  # metrics-listen: 127.0.0.1:9108       # optional HTTP /api/v1/metrics
```

- `cores` lists core enrollment addresses. The worker registers with the first one that answers; any core in the cluster works.
- `listen` is the worker's control port, which cores connect to.
- `advertise-address` is the address cores dial. It defaults to `listen` and is required when `listen` uses a wildcard address such as `0.0.0.0`.

Save the token in a file readable only by the worker's service, then start the worker:

```sh
core -config /path/to/worker.yaml -upf-token-file /run/ella/upf.token
```

After enrollment, remove the token file and restart with only `-config`.

## 4. Verify the deployment

1. Open **Integrations → UPFs** on each core. The worker should show **ready** with its control address, network instances, N3 addresses and N6 next hops.
2. Establish a UE session and pass traffic. The radio should use the worker's N3 address. With BGP enabled and NAT off, the UE's route on the upstream router is learned from the **core** with the **worker's** N6 address as next hop.
3. Add a second worker. New sessions go to the worker using the smaller fraction of its capacity; existing sessions stay where they are.
4. Interrupt one core's connection to a worker while keeping N3 and N6 up. If you restore it within `disconnected-limit`, that core resumes its sessions. Past the limit, only that core's sessions are released; other cores are unaffected.
