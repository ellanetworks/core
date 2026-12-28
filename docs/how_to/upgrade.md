---
description: Upgrade Ella Core to the next release, on a standalone node or a high-availability cluster.
---

# Upgrade

## Prerequisites

- Ella Core installed with [Install](install.md) or [Deploy a High Availability Cluster](deploy_ha_cluster.md).
- The target release is the next minor release after the running one.

## 1. Review the release notes

Read the [release notes](../reference/releases/index.md) of the target release. Apply any action listed under **Breaking changes**.

## 2. Back up

Create a backup with [Backup and Restore](backup_and_restore.md#backup).

## 3. Upgrade

=== "Standalone"

    === "Snap"

        Replace `1.25` with the target release:

        ```shell
        sudo snap refresh ella-core --channel=1.25/stable
        ```

    === "Binary"

        1. Stop Ella Core.
        2. In the directory where you extracted Ella Core, replace the binary with the target release (replace `amd64` with `arm64` on arm64 hosts):

            ```bash
            curl -L https://github.com/ellanetworks/core/releases/download/<target-version>/ella-core-linux-amd64.tar.gz | tar xz --strip-components=1 ella-core-linux-amd64/core
            ```

        3. Start Ella Core:

            ```bash
            sudo ./core --config core.yaml
            ```

    === "Docker"

        In `docker-compose.yaml`, set the image tag to the target release:

        ```yaml
        image: ghcr.io/ellanetworks/ella-core:<target-version>
        ```

        Recreate the container:

        ```shell
        docker compose up -d
        ```

    === "Kubernetes"

        If the `ella-core-encryption` Secret does not exist, create it:

        ```bash
        kubectl -n ella create secret generic ella-core-encryption --from-literal=key="$(openssl rand -base64 32)"
        ```

        Upgrade the chart:

        ```bash
        helm upgrade ella-core oci://ghcr.io/ellanetworks/charts/ella-core --version <target-version> --namespace ella -f values.yaml
        ```

        Wait for the rollout to complete:

        ```bash
        kubectl -n ella rollout status statefulset/ella-core
        ```

=== "High Availability"

    === "Snap"

        Upgrade the followers first and the leader last. Repeat these steps for each node:

        1. Open the **Cluster** page on any healthy node other than the one you are about to upgrade.
        2. Click **Drain** next to the node. Wait until its **Drain State** is `drained`.
        3. On that host, refresh the snap, replacing `1.25` with the target release:

            ```shell
            sudo snap refresh ella-core --channel=1.25/stable
            ```

        4. On the **Cluster** page, wait for the node to return to **Healthy**.
        5. Click **Resume** next to the node. Wait until its **Drain State** is `active`.

    === "Kubernetes"

        If the `ella-core-encryption` Secret does not exist, create it:

        ```bash
        kubectl -n ella create secret generic ella-core-encryption --from-literal=key="$(openssl rand -base64 32)"
        ```

        Upgrade the chart. The pods keep running the current release until you restart them:

        ```bash
        helm upgrade ella-core oci://ghcr.io/ellanetworks/charts/ella-core --version <target-version> --namespace ella -f values.yaml
        ```

        Upgrade the followers first and the leader last. Repeat these steps for each node `<n>`:

        1. Open the **Cluster** page on any healthy node other than the one you are about to upgrade.
        2. Click **Drain** next to the node. Wait until its **Drain State** is `drained`.
        3. Restart the node's pod:

            ```bash
            kubectl -n ella delete pod ella-core-<n>-0
            ```

        4. On the **Cluster** page, wait for the node to return to **Healthy**.
        5. Click **Resume** next to the node. Wait until its **Drain State** is `active`.
        6. Wait for the pod to be ready:

            ```bash
            kubectl -n ella wait --for=condition=Ready pod/ella-core-<n>-0 --timeout=10m
            ```

## 4. Verify

=== "Standalone"

    In the UI, confirm the version shown in the sidebar is the target release.

=== "High Availability"

    On the **Cluster** page, confirm:

    - Every node's **Version** is the target release.
    - Every node is **Healthy** and its **Drain State** is `active`.
    - **Schema** shows a single version.
    - No node is **Locked**.
