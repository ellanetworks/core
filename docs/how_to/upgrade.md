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

        ```shell
        sudo snap refresh ella-core
        ```

    === "Binary"

        1. Stop Ella Core.
        2. In the directory where you extracted Ella Core, replace the binary with the target release (replace `amd64` with `arm64` on arm64 hosts):

            ```bash
            curl -L https://github.com/ellanetworks/core/releases/download/<target-version>/ella-core-<target-version>-linux-amd64.tar.gz | tar xz --strip-components=1 ella-core-<target-version>-linux-amd64/core
            ```

        3. When upgrading from a release without encryption at rest, to keep the encryption key on an HSM, follow steps 1 to 5 of [Use an HSM](use_an_hsm.md), and start Ella Core as in its step 6 instead of the next step.
        4. Start Ella Core:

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
        3. On that host, refresh the snap:

            ```shell
            sudo snap refresh ella-core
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

    ```shell
    curl -k <ella-core-api-url>/api/v1/status
    ```

    Confirm `version` is the target release and `ready` is `true`.

=== "High Availability"

    On the **Cluster** page, confirm:

    - Every node's **Version** is the target release.
    - Every node is **Healthy** and its **Drain State** is `active`.
    - **Schema** shows a single version.

## 5. Confirm the encryption migration

Skip this step unless the previous release had no [encryption at rest](../explanation/encryption_at_rest.md#upgrading-an-existing-install).

1. On the **Cluster** page, confirm that no node is **Locked**. For a locked node whose log reports `matches none of the cluster's keys`, delete its key file, unless that key protects other data:

    ```shell
    sudo rm /var/snap/ella-core/common/data/encryption.key
    ```

    The node fetches the cluster's key from the leader within a minute.

2. Query the leader's [metrics](../reference/api/metrics.md):

    ```shell
    curl -k <ella-core-api-url>/api/v1/metrics | grep -E '^app_encryption_(migration_rows_remaining|verification_failures)'
    ```

    Wait until both values are `0`.

3. If `app_encryption_verification_failures` stays above `0`, find the secrets that failed in the leader's log:

    ```shell
    sudo snap logs -n all ella-core.cored | grep -E 'still not encrypted|cannot be decrypted'
    ```

    Delete or recreate each listed subscriber or key. The leader checks again every 10 minutes.

4. Confirm that the migration completed on the leader:

    ```shell
    sudo snap logs -n all ella-core.cored | grep 'Every stored secret is encrypted'
    ```

    If the leader logs `Waiting for every cluster member`, start the nodes that are down, or [remove them](../reference/api/cluster.md#remove-a-cluster-member) from the cluster.

5. On every node, confirm that the plaintext copies are removed:

    ```shell
    sudo snap logs -n all ella-core.cored | grep 'Removed the plaintext copies'
    ```

## 6. Back up the encryption key

Back up the encryption key with [Backup and Restore](backup_and_restore.md#back-up-the-encryption-key).

## Roll back

!!! warning
    A release with [encryption at rest](../explanation/encryption_at_rest.md#upgrading-an-existing-install) cannot be rolled back to a release without it, except by restoring the backup taken before the upgrade. Do not delete the encryption key.

=== "Standalone"

    === "Snap"

        1. Stop Ella Core:

            ```shell
            sudo snap stop --disable ella-core.cored
            ```

        2. Revert to the previous release:

            ```shell
            sudo snap revert ella-core
            ```

        3. Restore the backup with [Offline Restore](backup_and_restore.md#offline-restore-disaster-recovery).

    === "Binary"

        Run these steps in the directory where you extracted Ella Core.

        1. Stop Ella Core.
        2. Replace the binary with the previous release:

            ```bash
            curl -L https://github.com/ellanetworks/core/releases/download/<previous-version>/ella-core-<previous-version>-linux-amd64.tar.gz | tar xz --strip-components=1 ella-core-<previous-version>-linux-amd64/core
            ```

        3. Delete the database and copy the backup as `restore.bundle`:

            ```bash
            sudo rm -rf ella.db ella.db-wal ella.db-shm raft cluster-tls
            sudo cp backup.tar.gz restore.bundle
            ```

        4. Start Ella Core:

            ```bash
            sudo ./core --config core.yaml
            ```

    === "Docker"

        1. In `docker-compose.yaml`, set the image tag back to the previous release.
        2. Stop the container:

            ```shell
            docker compose stop
            ```

        3. Delete the database from the data volume:

            ```shell
            docker run --rm -v <project>_ella-data:/data alpine sh -c 'rm -rf /data/ella.db /data/ella.db-wal /data/ella.db-shm /data/raft /data/cluster-tls'
            ```

        4. Copy the backup into the data volume as `restore.bundle`:

            ```shell
            docker compose cp backup.tar.gz ella-core:/data/restore.bundle
            ```

        5. Recreate the container:

            ```shell
            docker compose up -d
            ```

    === "Kubernetes"

        1. Scale Ella Core down:

            ```bash
            kubectl -n ella scale statefulset/ella-core --replicas=0
            ```

        2. Start a pod that mounts the data volume:

            ```bash
            kubectl -n ella run restore --image=alpine --restart=Never \
              --overrides='{"spec":{"containers":[{"name":"restore","image":"alpine","command":["sleep","3600"],"volumeMounts":[{"name":"data","mountPath":"/data"}]}],"volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"data-ella-core-0"}}]}}'
            kubectl -n ella wait --for=condition=Ready pod/restore
            ```

        3. Delete the database and copy the backup as `restore.bundle`:

            ```bash
            kubectl -n ella exec restore -- sh -c 'rm -rf /data/ella.db /data/ella.db-wal /data/ella.db-shm /data/raft /data/cluster-tls'
            kubectl -n ella cp backup.tar.gz restore:/data/restore.bundle
            kubectl -n ella delete pod restore
            ```

        4. Roll the chart back to the previous release. This also scales Ella Core up:

            ```bash
            helm rollback ella-core --namespace ella
            ```

=== "High Availability"

    1. On every node, stop Ella Core and revert to the previous release:

        ```shell
        sudo snap stop --disable ella-core.cored
        sudo snap revert ella-core
        ```

    2. Restore the backup with [Offline Restore](backup_and_restore.md#offline-restore-disaster-recovery).
