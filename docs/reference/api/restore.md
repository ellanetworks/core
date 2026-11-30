---
description: RESTful API reference for managing database restores.
---

# Restore

This path restores the database from a provided backup file. The backup file must be uploaded as part of the request.

!!! warning "Standalone only"
    Online restore is available in standalone deployments only. Clustered deployments reject this endpoint with `409 Conflict`; use the offline `restore.bundle` disaster-recovery flow instead. See [Backup and Restore](../../how_to/backup_and_restore.md).

## Restore a Backup

| Method | Path              |
| ------ | ----------------- |
| POST   | `/api/v1/restore` |

### Parameters

- `backup` (file): The backup file to restore the database from. It must be a valid backup of the database.

The backup's secrets are re-encrypted under the node's current encryption keys. The node's encryption keys stay unchanged.

| Backup | Restorable with |
| ------ | --------------- |
| Same cluster, same key | `encryption.key` |
| Taken before a key change, or from another cluster | Its key as `encryption.key` or `encryption.previous-key` |
| Taken before encryption at rest | Any key. Its secrets are encrypted during the restore. |

A backup from another cluster is recorded in the audit log as `restore_foreign_backup`.

### Sample Response

```json
{
    "result": {
        "message": "Database restored successfully"
    }
}
```

### Response Codes

| Code  | Description |
| ----- | ----------- |
| `400` | The file is not a valid backup. |
| `409` | Clustering is enabled, a restore is in progress, the backup is newer than the database, or neither `encryption.key` nor `encryption.previous-key` is the [encryption key](../../explanation/encryption_at_rest.md#backups) of the backup. |
| `503` | The node's encryption keys are locked, or changed during the restore. Retry after the `Retry-After` delay. |
