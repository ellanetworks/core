---
description: RESTful API reference for the encryption keys of Ella Core.
---

# Encryption

The path requires Admin and an access token from a [login](auth.md#log-in): an API token gets `403`.

## Rotate the Keys

This path rotates the [encryption keys](../../explanation/encryption_at_rest.md#rotating-and-changing-the-key). Must be sent to the leader.

| Method | Path                         |
| ------ | ---------------------------- |
| POST   | `/api/v1/encryption/rotate`  |

### Parameters

None

### Sample Response

```json
{
    "result": {
        "message": "Encryption keys rotated"
    }
}
```

### Response Codes

| Code  | Description |
| ----- | ----------- |
| `403` | The request uses an API token, or the user is not an Admin. |
| `409` | Another rotation is in progress, the [encryption key is changing](../../how_to/change_the_encryption_key.md), the [upgrade migration](../../explanation/encryption_at_rest.md#upgrading-an-existing-install) has not finished, or the keys changed meanwhile. Retry. |
| `421` | The node is not the leader. |
| `503` | The node's [encryption keys are locked](../../explanation/encryption_at_rest.md#locked-nodes). |
