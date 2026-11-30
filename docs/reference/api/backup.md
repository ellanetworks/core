---
description: RESTful API reference for managing database backups.
---

# Backup

This path creates a backup of the Ella Core database.

The backup archive holds the secrets encrypted, and the wrapped data keys, but not the encryption key. It holds IMSIs, users and settings in the clear. Store and transfer it encrypted.

## Create a Backup

| Method | Path             |
| ------ | ---------------- |
| POST   | `/api/v1/backup` |

### Parameters

None

### Sample Response

The response contains the backup file as a downloadable attachment. 
