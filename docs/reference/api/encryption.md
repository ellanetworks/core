---
description: RESTful API reference for the encryption keys of Ella Core.
---

# Encryption

This section describes the RESTful API for managing the encryption keys of Ella Core.

## Rotate the Keys

This path rotates the [encryption keys](../../explanation/encryption_at_rest.md#rotating-and-changing-the-key). Must be sent to the leader. Requires admin privileges and a [login](auth.md#log-in) session: API tokens are refused.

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
