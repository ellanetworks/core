# Encryption

This section describes the RESTful API for managing the encryption keys of Ella Core.

## Rotate the Keys

This path rotates the [encryption keys](https://docs.ellanetworks.com/core/explanation/encryption_at_rest/#rotating-and-changing-the-key). Must be sent to the leader. Requires admin privileges and a [login](https://docs.ellanetworks.com/core/reference/api/auth/#log-in) session: API tokens are refused.

| Method | Path                        |
| ------ | --------------------------- |
| POST   | `/api/v1/encryption/rotate` |

### Parameters

None

### Sample Response

```
{
    "result": {
        "message": "Encryption keys rotated"
    }
}
```
