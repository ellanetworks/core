---
description: How emergency calls and texts work in Ella Core.
---

# Emergency Services

Ella Core carries emergency calls and texts to an IMS and an SMSC, which deliver them to a Public Safety Answering Point (PSAP).

## Emergency calls

3GPP gives emergency calls their own session: an emergency PDN connection on 4G, an emergency PDU session on 5G. The phone opens it on the network's emergency data network, without naming a data network. Ella Core advertises emergency support to phones while an emergency data network is served by a slice.

An emergency call does not depend on the caller's subscription, so the emergency data network has no policies. Its sessions get the QoS that 3GPP and GSMA IR.92 set for emergency calls, and ARP 1, the priority level reserved for emergency sessions:

| Flow | QCI / 5QI | ARP |
| ---- | --------- | --- |
| Signalling | 5 | 1 |
| Voice | 1 | 1 |
| Video | 2 | 1 |

Emergency sessions may pre-empt others and are never pre-empted.

3GPP limits the emergency session to IMS emergency traffic: it reaches only the P-CSCF and the data network's DNS server, and the IMS can open only emergency calls on it.

The IMS can ask Ella Core for the caller's IMSI, MSISDN and IMEISV, so the PSAP can call back a phone that is not registered with the IMS.

## Emergency texts

A text to an emergency number is an ordinary SMS for Ella Core, over NAS or over IMS. The SMSC recognises the emergency number and delivers the text to the emergency services, as [Ella SMSC](https://docs.ellanetworks.com/smsc/) does.
