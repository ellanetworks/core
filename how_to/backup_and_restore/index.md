# Backup and Restore

Ella Core stores all persistent data in an embedded database. You can create backups of this database to protect your data and restore it in case of data loss.

## Back up the encryption key

Copy the key file from any node:

```
sudo cp /var/snap/ella-core/common/data/encryption.key encryption.key
```

Copy `encryption.key`, next to `ella.db`, from any node.

Copy the key file from the container:

```
docker compose cp ella-core:/data/encryption.key encryption.key
```

Save the `ella-core-encryption` Secret:

```
kubectl -n ella get secret ella-core-encryption -o jsonpath='{.data.key}' | base64 -d > encryption.key
```

## Backup

1. Open Ella Core in your web browser.
1. Navigate to the **Backup and Restore** tab in the left-hand menu.
1. Click on the **Backup** button.
1. The backup file will be downloaded to your computer. Store and transfer it encrypted.

Note

This operation can also be done using the API. Please see the [backup API documentation](https://docs.ellanetworks.com/core/reference/api/backup/index.md) for more information.

## Restore on same instance

Restoring on the same instance will overwrite all existing data in your Ella Core installation. It is only supported on standalone deployments. For High Availability deployment, see the disaster recovery procedure.

1. Open Ella Core in your web browser.
1. Navigate to the **Backup and Restore** tab in the left-hand menu.
1. Click on the **Upload File** button.
1. Select the backup file you want to restore.

Note

This operation can also be done using the API. Please see the [restore API documentation](https://docs.ellanetworks.com/core/reference/api/restore/index.md) for more information.

## Offline Restore (Disaster Recovery)

This procedure can be used on new instances.

1. Stop the daemon on every node in the cluster, or the single standalone node:

   ```
   sudo snap stop ella-core.cored
   ```

1. On the node you seed from the backup, delete the old cluster state:

   ```
   sudo rm -rf /var/snap/ella-core/common/data/ella.db \
               /var/snap/ella-core/common/data/ella.db-wal \
               /var/snap/ella-core/common/data/ella.db-shm \
               /var/snap/ella-core/common/data/raft \
               /var/snap/ella-core/common/data/cluster-tls
   ```

1. Install the saved encryption key:

   ```
   sudo install -m 0600 encryption.key /var/snap/ella-core/common/data/encryption.key
   ```

1. Drop the backup archive into the data directory as `restore.bundle`:

   ```
   sudo cp backup.tar.gz /var/snap/ella-core/common/data/restore.bundle
   sudo chmod 600 /var/snap/ella-core/common/data/restore.bundle
   ```

1. Start the daemon on that node:

   ```
   sudo snap start --enable ella-core.cored
   ```

1. For a Standalone deployment, stop here.

1. On each remaining node, repeat step 2, then add it via the [join-token flow](https://docs.ellanetworks.com/core/how_to/deploy_ha_cluster/index.md).

Run these steps in the directory where you extracted Ella Core.

1. Stop Ella Core.

1. Delete the database:

   ```
   sudo rm -rf ella.db ella.db-wal ella.db-shm raft cluster-tls
   ```

1. Copy the saved encryption key as `encryption.key`, with mode `0600`.

1. Copy the backup as `restore.bundle`:

   ```
   sudo cp backup.tar.gz restore.bundle
   ```

1. Start Ella Core:

   ```
   sudo ./core --config core.yaml
   ```

1. Stop the container:

   ```
   docker compose stop
   ```

1. Delete the database from the data volume:

   ```
   docker run --rm -v <project>_ella-data:/data alpine sh -c 'rm -rf /data/ella.db /data/ella.db-wal /data/ella.db-shm /data/raft /data/cluster-tls'
   ```

1. Copy the saved encryption key:

   ```
   docker compose cp encryption.key ella-core:/data/encryption.key
   ```

1. Copy the backup into the data volume as `restore.bundle`:

   ```
   docker compose cp backup.tar.gz ella-core:/data/restore.bundle
   ```

1. Recreate the container:

   ```
   docker compose up -d
   ```

1. Scale Ella Core down:

   ```
   kubectl -n ella scale statefulset/ella-core --replicas=0
   ```

1. Install the saved encryption key:

   ```
   kubectl -n ella create secret generic ella-core-encryption --from-file=key=encryption.key \
     --dry-run=client -o yaml | kubectl apply -f -
   ```

1. Start a pod that mounts the data volume:

   ```
   kubectl -n ella run restore --image=alpine --restart=Never \
     --overrides='{"spec":{"containers":[{"name":"restore","image":"alpine","command":["sleep","3600"],"volumeMounts":[{"name":"data","mountPath":"/data"}]}],"volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"data-ella-core-0"}}]}}'
   kubectl -n ella wait --for=condition=Ready pod/restore
   ```

1. Delete the database and copy the backup as `restore.bundle`:

   ```
   kubectl -n ella exec restore -- sh -c 'rm -rf /data/ella.db /data/ella.db-wal /data/ella.db-shm /data/raft /data/cluster-tls'
   kubectl -n ella cp backup.tar.gz restore:/data/restore.bundle
   kubectl -n ella delete pod restore
   ```

1. Scale Ella Core up:

   ```
   kubectl -n ella scale statefulset/ella-core --replicas=1
   ```
