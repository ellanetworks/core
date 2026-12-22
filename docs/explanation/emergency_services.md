---
description: How emergency calls, emergency texts and public warnings work in Ella Core.
---

# Emergency Services

Ella Core carries emergency calls and texts to an IMS and an SMSC, which deliver them to a Public Safety Answering Point (PSAP). It also broadcasts public warnings to every phone in an area.

## Emergency calls

An emergency call is a voice or video call to an emergency number, such as 112 or 911. 3GPP gives emergency calls their own session. The phone opens it on the network's emergency data network. Ella Core advertises emergency support to phones while an emergency data network is served by a slice.

Any subscriber can make an emergency call, whatever their policies, so emergency sessions use fixed QoS instead of subscriber policies: the QCIs that GSMA IR.92 and IR.94 set for emergency calls, and ARP 1, which Ella Core reserves for emergency sessions:

| Flow | QCI / 5QI | ARP |
| ---- | --------- | --- |
| Signalling | 5 | 1 |
| Voice | 1 | 1 |
| Video | 2 | 1 |

Emergency sessions may pre-empt others and are never pre-empted.

## Emergency texts

A text to an emergency number is an ordinary SMS for Ella Core, over NAS or over IMS. The SMSC recognises the emergency number and delivers the text to the emergency services, as [Ella SMSC](https://docs.ellanetworks.com/smsc/) does.

## Public warnings

A public warning is an alert from the authorities, such as an earthquake, tsunami or missing-child alert, that pops up on every phone in an area. It reaches the phones through cell broadcast. In 3GPP networks, a cell broadcast centre (CBC) sends warnings to the MME or AMF, which forward them to the radios. Ella Core acts as the CBC itself.

Ella Core hands each warning to the radios, which broadcast it repeatedly until it ends. Radios that were offline or restarted receive the active warnings when they come back.
