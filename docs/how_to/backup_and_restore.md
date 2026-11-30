---
description: Step-by-step instructions to backup and restore Ella Core.
---

# Backup and Restore

Ella Core stores all persistent data in an embedded database. You can create backups of this database to protect your data and restore it in case of data loss.

## Back up the encryption key

=== "Snap"

    Copy the key file from any node:

    ```shell
    sudo cp /var/snap/ella-core/common/data/encryption.key encryption.key
    ```

=== "Binary"

    Copy `encryption.key`, next to `ella.db`, from any node.

=== "Docker"

    Copy the key file from the container:

    ```shell
    docker compose cp ella-core:/data/encryption.key encryption.key
    ```

=== "Kubernetes"

    Save the `ella-core-encryption` Secret:

    ```shell
    kubectl -n ella get secret ella-core-encryption -o jsonpath='{.data.key}' | base64 -d > encryption.key
    ```

## Backup

1. Open Ella Core in your web browser.
2. Navigate to the **Backup and Restore** tab in the left-hand menu.
3. Click on the **Backup** button.
4. The backup file will be downloaded to your computer. Store and transfer it encrypted.

!!! note
    This operation can also be done using the API. Please see the [backup API documentation](../reference/api/backup.md) for more information.

## Restore on same instance

Restoring on the same instance will overwrite all existing data in your Ella Core installation. It is only supported on standalone deployments. For High Availability deployment, see the disaster recovery procedure.

1. Open Ella Core in your web browser.
2. Navigate to the **Backup and Restore** tab in the left-hand menu.
3. Click on the **Upload File** button.
4. Select the backup file you want to restore.

!!! note
    This operation can also be done using the API. Please see the [restore API documentation](../reference/api/restore.md) for more information.

## Offline Restore (Disaster Recovery)

This procedure can be used on new instances.

=== "Snap"

    1. Stop the daemon on every node in the cluster, or the single standalone node:

        ```shell
        sudo snap stop ella-core.cored
        ```

    2. On the node you seed from the backup, delete the old cluster state:

        ```shell
        sudo rm -rf /var/snap/ella-core/common/data/ella.db \
                    /var/snap/ella-core/common/data/ella.db-wal \
                    /var/snap/ella-core/common/data/ella.db-shm \
                    /var/snap/ella-core/common/data/raft \
                    /var/snap/ella-core/common/data/cluster-tls
        ```

    3. Install the saved encryption key:

        ```shell
        sudo install -m 0600 encryption.key /var/snap/ella-core/common/data/encryption.key
        ```

    4. Drop the backup archive into the data directory as `restore.bundle`:

        ```shell
        sudo cp backup.tar.gz /var/snap/ella-core/common/data/restore.bundle
        sudo chmod 600 /var/snap/ella-core/common/data/restore.bundle
        ```

    5. Start the daemon on that node:

        ```shell
        sudo snap start --enable ella-core.cored
        ```

    6. For a Standalone deployment, stop here.

    7. On each remaining node, repeat step 2, then add it via the [join-token flow](deploy_ha_cluster.md).

=== "Binary"

    Run these steps in the directory where you extracted Ella Core.

    1. Stop Ella Core.
    2. Delete the database:

        ```bash
        sudo rm -rf ella.db ella.db-wal ella.db-shm raft cluster-tls
        ```

    3. Copy the saved encryption key as `encryption.key`, with mode `0600`.
    4. Copy the backup as `restore.bundle`:

        ```bash
        sudo cp backup.tar.gz restore.bundle
        ```

    5. Start Ella Core:

        ```bash
        sudo ./core --config core.yaml
        ```

=== "Docker"

    1. Stop the container:

        ```shell
        docker compose stop
        ```

    2. Delete the database from the data volume:

        ```shell
        docker run --rm -v <project>_ella-data:/data alpine sh -c 'rm -rf /data/ella.db /data/ella.db-wal /data/ella.db-shm /data/raft /data/cluster-tls'
        ```

    3. Copy the saved encryption key:

        ```shell
        docker compose cp encryption.key ella-core:/data/encryption.key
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

    2. Install the saved encryption key:

        ```bash
        kubectl -n ella create secret generic ella-core-encryption --from-file=key=encryption.key \
          --dry-run=client -o yaml | kubectl apply -f -
        ```

    3. Start a pod that mounts the data volume:

        ```bash
        kubectl -n ella run restore --image=alpine --restart=Never \
          --overrides='{"spec":{"containers":[{"name":"restore","image":"alpine","command":["sleep","3600"],"volumeMounts":[{"name":"data","mountPath":"/data"}]}],"volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"data-ella-core-0"}}]}}'
        kubectl -n ella wait --for=condition=Ready pod/restore
        ```

    4. Delete the database and copy the backup as `restore.bundle`:

        ```bash
        kubectl -n ella exec restore -- sh -c 'rm -rf /data/ella.db /data/ella.db-wal /data/ella.db-shm /data/raft /data/cluster-tls'
        kubectl -n ella cp backup.tar.gz restore:/data/restore.bundle
        kubectl -n ella delete pod restore
        ```

    5. Scale Ella Core up:

        ```bash
        kubectl -n ella scale statefulset/ella-core --replicas=1
        ```
