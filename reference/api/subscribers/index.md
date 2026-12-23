# Subscribers

This section describes the RESTful API for managing network subscribers. Network subscribers are the devices that connect to the private mobile network.

## List Subscribers

This path returns the list of network subscribers, ordered by IMSI.

| Method | Path                  |
| ------ | --------------------- |
| GET    | `/api/v1/subscribers` |

### Query Parameters

| Name           | In    | Type | Default | Allowed      | Description                                                                                                     |
| -------------- | ----- | ---- | ------- | ------------ | --------------------------------------------------------------------------------------------------------------- |
| `page`         | query | int  | `1`     | `>= 1`       | 1-based page index.                                                                                             |
| `per_page`     | query | int  | `25`    | `1…100`      | Number of items per page.                                                                                       |
| `radio`        | query | str  |         |              | Filter by the `ref` of the last serving radio, e.g. `gNB:001-01:00002a@24`.                                     |
| `data_network` | query | str  |         |              | Filter by data network name.                                                                                    |
| `search`       | query | str  |         | ≤ 254 chars  | Filter by IMSI, MSISDN or description substring.                                                                |
| `imsi`         | query | str  |         | ≤ 100 values | Only the subscribers with these IMSIs. Repeat for each IMSI, e.g. `?imsi=001010000000001&imsi=001010000000002`. |

### Sample Response

```
{
    "result": {
        "items": [
            {
                "imsi": "001010100007487",
                "profile_name": "default",
                "description": "Warehouse gate reader",
                "msisdn": "+15551230001",
                "status": {
                    "registered": true,
                    "connection_state": "connected",
                    "systems": ["5G"],
                    "num_sessions": 1,
                    "last_seen_at": "2026-03-16T12:34:56Z",
                    "last_seen_radio": "gNB-1",
                    "last_seen_radio_ref": "gNB:001-01:00002a@24"
                }
            }
        ],
        "page": 1,
        "per_page": 10,
        "total_count": 1
    }
}
```

`description` and `msisdn` are omitted from an item when unset.

## Create a Subscriber

This path creates a new network subscriber.

| Method | Path                  |
| ------ | --------------------- |
| POST   | `/api/v1/subscribers` |

### Parameters

- `imsi` (string): The IMSI of the subscriber. Must be a 15-digit string starting with `<mcc><mnc>`.
- `key` (string): The key of the subscriber. Must be a 32-character hexadecimal string.
- `sequenceNumber` (string): The sequence number of the subscriber. Must be a 6-byte hexadecimal string.
- `profile_name` (string): The profile name of the subscriber. Must be the name of an existing profile.
- `opc` (optional string): The operator code of the subscriber. If not provided, it will be generated automatically using the Operator Code (OP) and the `key` parameter.
- `description` (optional string): A free-text note about the subscriber. At most 64 characters.
- `msisdn` (optional string): The subscriber's phone number in E.164 format, for example `+15551230001`. Unique across subscribers. Required for SMS.

### Sample Response

```
{
    "result": {
        "message": "Subscriber created successfully"
    }
}
```

## Update a Subscriber

This path updates an existing network subscriber.

| Method | Path                         |
| ------ | ---------------------------- |
| PUT    | `/api/v1/subscribers/{imsi}` |

### Parameters

- `profile_name` (string): The profile name of the subscriber.
- `description` (optional string): A free-text note about the subscriber. At most 64 characters. This path replaces the subscriber in full, so omitting the field clears the stored note.
- `msisdn` (optional string): The subscriber's phone number in E.164 format, for example `+15551230001`. Unique across subscribers. This path replaces the subscriber in full, so omitting the field clears the stored MSISDN.

### Sample Response

```
{
    "result": {
        "message": "Subscriber updated successfully"
    }
}
```

## Get a Subscriber

This path returns the details of a specific network subscriber.

| Method | Path                         |
| ------ | ---------------------------- |
| GET    | `/api/v1/subscribers/{imsi}` |

### Parameters

None

### Sample Response

```
{
  "result": {
    "imsi": "001010100007487",
    "profile_name": "default",
    "description": "Warehouse gate reader",
    "msisdn": "+15551230001",
    "registrations": [
      {
        "system": "5G",
        "registered": true,
        "connection_state": "connected",
        "radio": "gNB-1",
        "radio_ref": "gNB:001-01:00002a@24",
        "last_seen_at": "2026-03-16T12:34:56Z",
        "imei": "359881234567890",
        "ciphering_algorithm": "128-NEA2",
        "integrity_algorithm": "128-NIA2",
        "ims_voice_over_ps": true,
        "connection": {
          "amf_ue_ngap_id": 12,
          "ran_ue_ngap_id": 39
        }
      },
      {
        "system": "4G",
        "registered": false,
        "connection_state": null,
        "radio": "eNB-7",
        "last_seen_at": "2026-03-16T12:30:11Z",
        "connection": null
      }
    ],
    "sessions": [
      {
        "system": "5G",
        "id": 1,
        "status": "active",
        "ip_type": "IPv4v6",
        "ipv4_address": "10.45.0.2",
        "ipv6_prefix": "2001:db8::/64",
        "data_network": "internet",
        "slice": {
          "sst": 1,
          "sd": "000001"
        },
        "ambr_uplink": "100 Mbps",
        "ambr_downlink": "200 Mbps"
      }
    ],
    "ims": {
      "private_identity": "001010100007487@ims.mnc001.mcc001.3gppnetwork.org",
      "scscf_name": "sip:scscf.ims.mnc001.mcc001.3gppnetwork.org:6060",
      "public_identities": [
        {
          "identity": "sip:+15551230001@ims.mnc001.mcc001.3gppnetwork.org",
          "barred": false,
          "registration_set": "mmtel",
          "user_state": "registered"
        },
        {
          "identity": "tel:+15551230001",
          "barred": false,
          "registration_set": "mmtel",
          "user_state": "registered"
        },
        {
          "identity": "sip:001010100007487@ims.mnc001.mcc001.3gppnetwork.org",
          "barred": true,
          "registration_set": "mmtel",
          "user_state": "registered"
        },
        {
          "identity": "sip:mcptt-15551230001@ims.mnc001.mcc001.3gppnetwork.org",
          "barred": false,
          "registration_set": "mcptt",
          "user_state": "not_registered"
        }
      ]
    },
    "ip_sm_gw": {
      "number": "+15550000100",
      "diameter_host": "ipsmgw.ims.mnc001.mcc001.3gppnetwork.org",
      "diameter_realm": "ims.mnc001.mcc001.3gppnetwork.org"
    }
  }
}
```

`description` and `msisdn` are omitted when unset. `ims` is omitted when the subscriber's profile has no policy on an IMS data network and the subscriber has no IMS registration. `ip_sm_gw` is omitted when no IP-SM-GW is registered for the subscriber.

### Registrations

`registrations` holds one entry per mobility-management context. It is empty for a subscriber the core has never served.

| Field                 | Description                                                                                                                                                                           |
| --------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `system`              | `5G` or `4G`. The core that registered the device.                                                                                                                                    |
| `registered`          | RM state in 5G, EMM state in 4G. `false` on an entry the core remembers but holds no context for.                                                                                     |
| `connection_state`    | `connected`, `idle`, or `null`. CM state in 5G, ECM state in 4G.                                                                                                                      |
| `radio`               | Name of the radio serving this registration, or of the last one that did when the device is idle or deregistered. Absent when that radio sent no name.                                |
| `radio_ref`           | `ref` of the radio serving this registration, or of the last one that did when the device is idle or deregistered.                                                                    |
| `last_seen_at`        | Timestamp of last activity in this system (RFC 3339).                                                                                                                                 |
| `imei`                | 15-digit IMEI of the device. Absent once the core has released the context.                                                                                                           |
| `ciphering_algorithm` | `NEA0` / `128-NEA1..3` in 5G, `EEA0` / `128-EEA1..3` in 4G. Absent when none is established.                                                                                          |
| `integrity_algorithm` | `NIA0` / `128-NIA1..3` in 5G, `EIA0` / `128-EIA1..3` in 4G. Absent when none is established.                                                                                          |
| `ims_voice_over_ps`   | IMS voice over PS session indicator sent to the device in the registration accept (5G) or attach and tracking area update accept (4G). Absent once the core has released the context. |
| `connection`          | UE-associated logical connection, or `null` when the device holds none.                                                                                                               |

### Connection identifiers

`connection` carries only the identifier pair belonging to the registration's `system`.

| Field            | System | Description                                                                                                                                                                   |
| ---------------- | ------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `amf_ue_ngap_id` | 5G     | AMF UE NGAP ID, `INTEGER (0..2^40-1)`. Allocated by the core.                                                                                                                 |
| `ran_ue_ngap_id` | 5G     | RAN UE NGAP ID, `INTEGER (0..2^32-1)`. Allocated by the serving radio. Absent until the radio allocates one, for example on a handover target before it accepts the handover. |
| `mme_ue_s1ap_id` | 4G     | MME UE S1AP ID, `INTEGER (0..2^32-1)`. Allocated by the core.                                                                                                                 |
| `enb_ue_s1ap_id` | 4G     | eNB UE S1AP ID, `INTEGER (0..2^24-1)`. Allocated by the serving radio. Absent until the radio allocates one.                                                                  |

### Sessions

| Field          | Description                                                                                                              |
| -------------- | ------------------------------------------------------------------------------------------------------------------------ |
| `system`       | `5G` or `4G`, matching a registration's `system`.                                                                        |
| `id`           | PDU Session ID (5G) or linked EPS Bearer ID (4G).                                                                        |
| `status`       | Session status (for example `active`, `inactive`).                                                                       |
| `ip_type`      | `IPv4`, `IPv6` or `IPv4v6`.                                                                                              |
| `data_network` | DNN (5G) or APN (4G).                                                                                                    |
| `slice`        | S-NSSAI. 5G only.                                                                                                        |
| `bearers`      | The session's QoS flows (5G) or EPS bearers (4G), the default one first. Omitted when the core holds no session context. |

### Bearers

| Field                        | Description                                                                        |
| ---------------------------- | ---------------------------------------------------------------------------------- |
| `id`                         | QFI (5G) or EPS Bearer ID (4G).                                                    |
| `default`                    | `true` for the session's default QoS flow or bearer.                               |
| `var5qi`                     | 5QI (5G) or QCI (4G).                                                              |
| `arp`                        | ARP priority level, 1 (highest) to 15.                                             |
| `preemption_capability`      | `may_preempt` or `not_preempt`.                                                    |
| `preemption_vulnerability`   | `preemptable` or `not_preemptable`.                                                |
| `mbr_uplink`, `mbr_downlink` | Maximum bitrate. Present on GBR QoS flows and bearers.                             |
| `gbr_uplink`, `gbr_downlink` | Guaranteed bitrate. Present on GBR QoS flows and bearers.                          |
| `rules`                      | IDs of the PCC rules the QoS flow or bearer carries, such as those of an IMS call. |

### IMS

| Field                                  | Description                                                                                                                                                                                                                                                                                                                                                                                                                         |
| -------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `private_identity`                     | IMS private identity (IMPI): `<imsi>@<IMS home domain>`.                                                                                                                                                                                                                                                                                                                                                                            |
| `scscf_name`                           | S-CSCF serving the subscriber. Absent when the subscriber is not registered in IMS.                                                                                                                                                                                                                                                                                                                                                 |
| `public_identities`                    | IMS public identities (IMPU): `sip:+<msisdn>@<IMS home domain>` and `tel:+<msisdn>` when the subscriber has an MSISDN, `sip:mcptt-<msisdn>@<IMS home domain>` when it also has an MCPTT service profile, and `sip:<imsi>@<IMS home domain>`, which is barred, also in the derived home domain when another [IMS home domain](https://docs.ellanetworks.com/core/reference/api/integrations/#update-the-ims-settings) is configured. |
| `public_identities[].identity`         | The public identity.                                                                                                                                                                                                                                                                                                                                                                                                                |
| `public_identities[].barred`           | `true` when the identity cannot be used for calls.                                                                                                                                                                                                                                                                                                                                                                                  |
| `public_identities[].registration_set` | `mmtel` or `mcptt`.                                                                                                                                                                                                                                                                                                                                                                                                                 |
| `public_identities[].user_state`       | The state of the identity's registration set: `registered`, `registered_unreg_services`, `authentication_pending` or `not_registered`.                                                                                                                                                                                                                                                                                              |

### IP-SM-GW

The IP-SM-GW that registered for the subscriber. While it is registered, Ella Core sends the SMSC's routing requests for the subscriber to it.

| Field            | Description                        |
| ---------------- | ---------------------------------- |
| `number`         | IP-SM-GW number in E.164 format.   |
| `diameter_host`  | Diameter identity of the IP-SM-GW. |
| `diameter_realm` | Diameter realm of the IP-SM-GW.    |

## Deregister a Subscriber from IMS

This path clears a subscriber's IMS registration and its registered IP-SM-GW. Ella Core asks the S-CSCF to deregister the subscriber, which ends the subscriber's calls, and the phone registers again. Ella Core clears its own state even if the S-CSCF does not answer, so use this path to recover when the IMS stopped without deregistering the subscriber.

| Method | Path                                        |
| ------ | ------------------------------------------- |
| POST   | `/api/v1/subscribers/{imsi}/ims/deregister` |

### Parameters

None

### Sample Response

```
{
    "result": {
        "message": "IMS registration cleared",
        "acknowledged": true
    }
}
```

`acknowledged` is `false` when the S-CSCF did not answer. The S-CSCF may then still consider the subscriber registered.

## Get Subscriber Credentials

This path returns the authentication credentials for a specific subscriber.

| Method | Path                                     |
| ------ | ---------------------------------------- |
| GET    | `/api/v1/subscribers/{imsi}/credentials` |

### Parameters

None

### Sample Response

```
{
    "result": {
        "key": "5122250214c33e723a5dd523fc145fc0",
        "opc": "981d464c7c52eb6e5036234984ad0bcf",
        "sequenceNumber": "16f3b3f70fc7"
    }
}
```

## Delete a Subscriber

This path deletes a subscriber from Ella Core.

| Method | Path                         |
| ------ | ---------------------------- |
| DELETE | `/api/v1/subscribers/{imsi}` |

### Parameters

None

### Sample Response

```
{
    "result": {
        "message": "Subscriber deleted successfully"
    }
}
```
