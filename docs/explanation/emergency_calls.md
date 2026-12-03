---
description: How Ella Core carries emergency calls to the IMS.
---

# Emergency Calls

Ella Core carries emergency calls on one data network, the emergency data network, to an IMS such as Ella IMS, which delivers them to a Public Safety Answering Point (PSAP).

## The emergency data network

A phone makes an emergency call on its own emergency PDN connection (4G) or PDU session (5G). It sends no data network name: Ella Core opens the session on the emergency data network and its slice.

The emergency data network has no policies. Its sessions get fixed values, whatever the subscriber's profile:

| Flow | QCI / 5QI | ARP |
| ---- | --------- | --- |
| Signalling (default bearer or QoS flow) | 5 | 1 |
| Voice | 1 | 1 |
| Video | 2 | 1 |

ARP 1 is reserved for emergency sessions, so no policy uses it, and mission critical calls get at most ARP 2. Emergency sessions may pre-empt others and are never pre-empted.

## What phones see

While an emergency data network is served by a slice, Ella Core tells phones that it supports emergency calls over IMS, in the Attach, Tracking Area Update and Registration Accept. Without it, phones do not place emergency calls over IMS on this network.

## Isolation

A session on the emergency data network reaches only the P-CSCF addresses and the data network's DNS server. A normal session cannot use the emergency data network, and over Rx the IMS can only open emergency calls on it.

## Caller identity

When the IMS asks over Rx, Ella Core returns the caller's IMSI, MSISDN and IMEISV, so the PSAP can call back a phone that is not registered with the IMS.

## Not supported yet

- Emergency attach and emergency registration, for phones without service, such as phones without a SIM or with a SIM the network does not know. Ella Core rejects them, and the phone tries another network.
- The Emergency Number List.
- Network-provided location to the IMS over Rx.
