---
description: RESTful API reference for broadcasting public warnings.
---

# Public Warnings

Ella Core broadcasts public warnings through its 4G and 5G radios.

## List Public Warnings

This path returns the public warnings, newest first.

| Method | Path                   |
| ------ | ---------------------- |
| GET    | `/api/v1/ran/warnings` |

### Response Fields

| Field                  | Type    | Description |
| ---------------------- | ------- | ----------- |
| `id`                   | string  | Warning ID. |
| `message_identifier`   | int     | TS 23.041 message identifier. |
| `serial_number`        | int     | TS 23.041 serial number. |
| `text`                 | string  | Warning text. Empty for an ETWS warning without text. |
| `emergency_user_alert` | boolean | ETWS only. The UE alerts the user. |
| `popup`                | boolean | ETWS only. The UE displays a popup. |
| `repetition_period`    | int     | Seconds between broadcasts. |
| `number_of_broadcasts` | int     | Number of broadcasts. `0` broadcasts until cancelled. |
| `tracking_areas`       | array   | Tracking areas the warning is broadcast in. Empty when broadcast through every radio. |
| `state`                | string  | `active`, `finished` or `cancelled`. |
| `created_at`           | string  | When the warning was created (RFC 3339). |
| `cancelled_at`         | string  | When the warning was last cancelled (RFC 3339). Absent unless cancelled. |

A warning is `finished` once `repetition_period` × `number_of_broadcasts` seconds have passed since `created_at`. A warning with `number_of_broadcasts` `0` stays `active` until cancelled.

### Sample Response

```json
{
    "result": [
        {
            "id": "0193b6f2-8c1e-7a3d-9f4b-2e5d6c7a8b90",
            "message_identifier": 4370,
            "serial_number": 16400,
            "text": "Evacuate the north building now.",
            "emergency_user_alert": false,
            "popup": false,
            "repetition_period": 60,
            "number_of_broadcasts": 0,
            "tracking_areas": [
                { "mcc": "001", "mnc": "01", "tac": "000001" }
            ],
            "state": "active",
            "created_at": "2026-12-14T15:04:05Z"
        }
    ]
}
```

## Create a Public Warning

This path creates a public warning and broadcasts it through the online radios that serve its tracking areas.

| Method | Path                   |
| ------ | ---------------------- |
| POST   | `/api/v1/ran/warnings` |

### Parameters

- `message_identifier` (integer): TS 23.041 message identifier. Allowed values are listed in [Message Identifiers](#message-identifiers).
- `text` (string, optional): Warning text. Required unless `message_identifier` is an ETWS identifier. At most 1395 characters of the GSM 7-bit default alphabet, or 615 characters when the text uses other characters.
- `emergency_user_alert` (boolean, optional): ETWS only. The UE alerts the user. Defaults to `true`.
- `popup` (boolean, optional): ETWS only. The UE displays a popup. Defaults to `true`.
- `repetition_period` (integer): Seconds between broadcasts, from 0 to 131071. `0` is allowed only when `number_of_broadcasts` is `1`.
- `number_of_broadcasts` (integer, optional): Number of broadcasts, from 0 to 65535. `0` broadcasts until cancelled. Defaults to `0`.
- `tracking_areas` (array, optional): Tracking areas to broadcast in, each with `mcc`, `mnc` and `tac` (6 hexadecimal digits). Empty or absent broadcasts through every radio. 4G radios receive only tracking areas whose TAC fits in 16 bits.

### Message Identifiers

| Value       | Warning system | Meaning (TS 23.041 table 9.4.1.2.2-1) |
| ----------- | -------------- | ------------------------------------- |
| 4352        | ETWS           | Earthquake warning. |
| 4353        | ETWS           | Tsunami warning. |
| 4354        | ETWS           | Earthquake and tsunami combined warning. |
| 4355        | ETWS           | Test message. |
| 4356        | ETWS           | Other emergency types. |
| 4370        | CMAS / EU-Alert / KPAS | CMAS Presidential Level Alert, EU-Alert Level 1, KPAS Class 0. |
| 4371 – 4372 | CMAS / EU-Alert / KPAS | CMAS Extreme Alert, EU-Alert Level 2, KPAS Class 1. |
| 4373 – 4378 | CMAS / EU-Alert / KPAS | CMAS Severe Alert, EU-Alert Level 3, KPAS Class 1. |
| 4379        | CMAS / EU-Alert / KPAS | Child Abduction Emergency (Amber Alert), EU-Amber. |
| 4380        | CMAS           | Required Monthly Test. |
| 4381        | CMAS           | Exercise. |
| 4382        | CMAS           | Operator defined use. |
| 4396        | CMAS / EU-Alert | Public Safety Alert, EU-Alert Level 4. |
| 4398        | CMAS           | State/Local WEA Test. |

### Sample Request

```json
{
    "message_identifier": 4370,
    "text": "Evacuate the north building now.",
    "repetition_period": 60,
    "tracking_areas": [
        { "mcc": "001", "mnc": "01", "tac": "000001" }
    ]
}
```

### Sample Response

```json
{
    "result": {
        "message": "Warning created",
        "id": "0193b6f2-8c1e-7a3d-9f4b-2e5d6c7a8b90"
    }
}
```

## Get a Public Warning

This path returns a public warning.

| Method | Path                        |
| ------ | --------------------------- |
| GET    | `/api/v1/ran/warnings/{id}` |

### Sample Response

```json
{
    "result": {
        "id": "0193b6f2-8c1e-7a3d-9f4b-2e5d6c7a8b90",
        "message_identifier": 4352,
        "serial_number": 28672,
        "text": "",
        "emergency_user_alert": true,
        "popup": true,
        "repetition_period": 10,
        "number_of_broadcasts": 0,
        "tracking_areas": [],
        "state": "cancelled",
        "created_at": "2026-12-14T15:04:05Z",
        "cancelled_at": "2026-12-14T15:20:00Z"
    }
}
```

## Cancel a Public Warning

This path cancels a public warning and sends the cancel to every connected radio. Cancelling an already-cancelled warning sends the cancel again. The warning stays in the list in the `cancelled` state, and `cancelled_at` holds the time of the latest cancel.

| Method | Path                               |
| ------ | ---------------------------------- |
| POST   | `/api/v1/ran/warnings/{id}/cancel` |

### Sample Response

```json
{
    "result": {
        "message": "Warning cancelled"
    }
}
```
