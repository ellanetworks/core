# Upgrade

## Prerequisites

- Ella Core installed with [Install](https://docs.ellanetworks.com/core/how_to/install/index.md) or [Deploy a High Availability Cluster](https://docs.ellanetworks.com/core/how_to/deploy_ha_cluster/index.md).
- The target release is the next minor release after the running one.

## 1. Review the release notes

Read the [release notes](https://docs.ellanetworks.com/core/reference/releases/index.md) of the target release. Apply any action listed under **Breaking changes**.

## 2. Back up

Create a backup with [Backup and Restore](https://docs.ellanetworks.com/core/how_to/backup_and_restore/#backup).

## 3. Upgrade

Replace `1.25` with the target release:

```
sudo snap refresh ella-core --channel=1.25/stable
```

1. Stop Ella Core.

1. In the directory where you extracted Ella Core, replace the binary with the target release (replace `amd64` with `arm64` on arm64 hosts):

   ```
   curl -L https://github.com/ellanetworks/core/releases/download/<target-version>/ella-core-linux-amd64.tar.gz | tar xz --strip-components=1 ella-core-linux-amd64/core
   ```

1. Start Ella Core:

   ```
   sudo ./core --config core.yaml
   ```

In `docker-compose.yaml`, set the image tag to the target release:

```
image: ghcr.io/ellanetworks/ella-core:<target-version>
```

Recreate the container:

```
docker compose up -d
```

If the `ella-core-encryption` Secret does not exist, create it:

```
kubectl -n ella create secret generic ella-core-encryption --from-literal=key="$(openssl rand -base64 32)"
```

Upgrade the chart:

```
helm upgrade ella-core oci://ghcr.io/ellanetworks/charts/ella-core --version <target-version> --namespace ella -f values.yaml
```

Wait for the rollout to complete:

```
kubectl -n ella rollout status statefulset/ella-core
```

Upgrade the followers first and the leader last. Repeat these steps for each node:

1. Open the **Cluster** page on any healthy node other than the one you are about to upgrade.

1. Click **Drain** next to the node. Wait until its **Drain State** is `drained`.

1. On that host, refresh the snap, replacing `1.25` with the target release:

   ```
   sudo snap refresh ella-core --channel=1.25/stable
   ```

1. On the **Cluster** page, wait for the node to return to **Healthy**.

1. Click **Resume** next to the node. Wait until its **Drain State** is `active`.

If the `ella-core-encryption` Secret does not exist, create it:

```
kubectl -n ella create secret generic ella-core-encryption --from-literal=key="$(openssl rand -base64 32)"
```

Upgrade the chart. The pods keep running the current release until you restart them:

```
helm upgrade ella-core oci://ghcr.io/ellanetworks/charts/ella-core --version <target-version> --namespace ella -f values.yaml
```

Upgrade the followers first and the leader last. Repeat these steps for each node `<n>`:

1. Open the **Cluster** page on any healthy node other than the one you are about to upgrade.

1. Click **Drain** next to the node. Wait until its **Drain State** is `drained`.

1. Restart the node's pod:

   ```
   kubectl -n ella delete pod ella-core-<n>-0
   ```

1. On the **Cluster** page, wait for the node to return to **Healthy**.

1. Click **Resume** next to the node. Wait until its **Drain State** is `active`.

1. Wait for the pod to be ready:

   ```
   kubectl -n ella wait --for=condition=Ready pod/ella-core-<n>-0 --timeout=10m
   ```

## 4. Verify

In the UI, confirm the version shown in the sidebar is the target release.

On the **Cluster** page, confirm:

- Every node's **Version** is the target release.
- Every node is **Healthy** and its **Drain State** is `active`.
- **Schema** shows a single version.
- No node is **Locked**.
