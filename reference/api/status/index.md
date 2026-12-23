# Status

## Get the status

This path returns the status of Ella core.

| Method | Path             |
| ------ | ---------------- |
| GET    | `/api/v1/status` |

### Parameters

None

### Response Headers

When clustering is enabled, the response includes an `X-Ella-Role` header with the Raft role of the responding node (`Leader`, `Follower`, `Candidate`, `Shutdown`, or `Unknown`). Load balancers can use this header to direct write traffic to the leader.

### Sample Response

```
{
    "result": {
        "version": "v1.23.0",
        "revision": "388ce92244a0b304e9f6c15e3f896acee6fe7b1a",
        "initialized": true,
        "ready": true,
        "schemaVersion": 9,
        "datapathAttachMode": "xdp-native",
        "datapathRevision": 42,
        "encryptionKey": "file",
        "cluster": {
            "enabled": false,
            "nodeId": "0199c4f1-2a7e-7b31-9c5d-1f2e3a4b5c6d",
            "appliedIndex": 42
        }
    }
}
```

| Field                  | Description                                                                                                                                                                                                                                                                                      |
| ---------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `cluster.appliedIndex` | Index of the last change this node applied to its database.                                                                                                                                                                                                                                      |
| `datapathRevision`     | Index of the last change this node's datapath and sessions enforce. `0` until the node has started them. Lower than `cluster.appliedIndex` while the node applies a change, or while applying it fails. Never decreases while the node runs.                                                     |
| `encryptionKey`        | Where this node's [encryption key](https://docs.ellanetworks.com/core/explanation/encryption_at_rest/#the-encryption-key) is: `file`, a key file, or `pkcs11`, an HSM. The `encryption.key.type` of its [configuration file](https://docs.ellanetworks.com/core/reference/config_file/index.md). |

When clustering is enabled, the response includes a `cluster` object:

```
{
    "result": {
        "version": "v1.23.0",
        "revision": "388ce92244a0b304e9f6c15e3f896acee6fe7b1a",
        "initialized": true,
        "ready": true,
        "schemaVersion": 9,
        "datapathAttachMode": "xdp-native",
        "datapathRevision": 42,
        "encryptionKey": "file",
        "cluster": {
            "enabled": true,
            "role": "Leader",
            "nodeId": 1,
            "isLeader": true,
            "leaderNodeId": 1,
            "appliedIndex": 42,
            "clusterId": "my-cluster",
            "leaderAPIAddress": "https://10.0.0.1:5002"
        }
    }
}
```

## Check Liveness

This path answers while the process serves HTTP. It takes no token.

| Method | Path            |
| ------ | --------------- |
| GET    | `/api/v1/livez` |

It answers `204 No Content`.

## Check Readiness

This path returns whether the node is ready to receive traffic, and the result of each check. It takes no token.

| Method | Path             |
| ------ | ---------------- |
| GET    | `/api/v1/readyz` |

### Query Parameters

| Name      | Type    | Description                               |
| --------- | ------- | ----------------------------------------- |
| `cluster` | boolean | Add the `cluster` check. Default `false`. |

### Checks

| Name          | Passes when                                                                                                               |
| ------------- | ------------------------------------------------------------------------------------------------------------------------- |
| `shutdown`    | The node is not stopping.                                                                                                 |
| `member`      | The node finished starting and, in a cluster, joined it.                                                                  |
| `initialized` | Clustering is disabled, or a user exists.                                                                                 |
| `drain`       | Clustering is disabled, or the node is not draining or drained.                                                           |
| `database`    | The database answers.                                                                                                     |
| `leader`      | The node leads, or heard from the leader within twice the election timeout.                                               |
| `encryption`  | The node unlocked its [encryption keys](https://docs.ellanetworks.com/core/explanation/encryption_at_rest/#locked-nodes). |
| `cluster`     | Clustering is disabled, or the node leads and the cluster is healthy. Only with `cluster=true`.                           |

### Response Fields

| Field             | Type    | Description                         |
| ----------------- | ------- | ----------------------------------- |
| `ready`           | boolean | Whether every check passes.         |
| `checks`          | array   | The checks, in order.               |
| `checks[].name`   | string  | Name of the check.                  |
| `checks[].ok`     | boolean | Whether it passes.                  |
| `checks[].detail` | string  | Why it fails. Empty when it passes. |

### Sample Response

```
{
    "result": {
        "ready": false,
        "checks": [
            {"name": "shutdown", "ok": true, "detail": ""},
            {"name": "member", "ok": true, "detail": ""},
            {"name": "initialized", "ok": true, "detail": ""},
            {"name": "drain", "ok": true, "detail": ""},
            {"name": "database", "ok": true, "detail": ""},
            {"name": "leader", "ok": false, "detail": "no contact with the cluster leader for 12s"}
        ]
    }
}
```
