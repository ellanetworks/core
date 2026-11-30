---
description: Step-by-step instructions to backup and restore Ella Core.
---

# Backup and Restore

Ella Core stores all persistent data in an embedded database. You can create backups of this database to protect your data and restore it in case of data loss.

Keep a copy of the [encryption key](../explanation/encryption_at_rest.md), apart from the backups. A backup cannot be restored without it.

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

With an HSM, keep a copy of the key on another HSM.

## Backup

1. Open Ella Core in your web browser.
2. Navigate to the **Backup and Restore** tab in the left-hand menu.
3. Click on the **Backup** button.
4. The backup file will be downloaded to your computer. Its secrets are encrypted, but IMSIs, users and settings are not. Store and transfer it encrypted.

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

## Restore a backup encrypted under another key

Use this procedure for a backup taken before the encryption key was changed, or on another deployment.

1. Install the backup's key next to the current key:

    ```shell
    sudo install -m 0600 backup.key /var/snap/ella-core/common/data/encryption-backup.key
    ```

2. Add to `/var/snap/ella-core/common/core.yaml`:

    ```yaml
    encryption:
      previous-key:
        file:
          path: /var/snap/ella-core/common/data/encryption-backup.key
    ```

3. Restart Ella Core:

    ```shell
    sudo snap restart ella-core.cored
    ```

4. Restore the backup, as in [Restore on same instance](#restore-on-same-instance).
5. Remove `previous-key` from `core.yaml`, restart Ella Core, and delete `encryption-backup.key`.

## Offline Restore (Disaster Recovery)

This procedure can be used on new instances.

Paths below assume the default data directory `/var/snap/ella-core/common/data` (the directory holding `db.path`).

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

3. If the node does not hold the encryption key, as on new hardware, install the saved key:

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
