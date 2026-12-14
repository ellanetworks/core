---
description: How emergency calls, emergency texts and public warnings work in Ella Core.
---

# Emergency Services

Ella Core carries emergency calls and texts to an IMS and an SMSC, which deliver them to a Public Safety Answering Point (PSAP). It also broadcasts public warnings to every phone in an area.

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

## Public warnings

A public warning reaches every phone in an area, registered or not, through cell broadcast. In 3GPP networks, a cell broadcast centre (CBC) sends the warning to the MME or AMF, which forwards it to the radios. Ella Core plays the CBC itself: an operator creates a warning through the [API](../reference/api/public_warnings.md), and Ella Core sends it to its radios. There is no external CBC to run.

Warning systems share message identifiers: 4370 is a CMAS Presidential Level Alert, an EU-Alert Level 1 and a KPAS Class 0 alert. Ella Core therefore takes the identifier itself rather than a warning system. It accepts only the identifiers for the local language, which phones display without filtering on the user's language settings.

ETWS identifiers carry a primary notification that phones act on before reading any text: an earthquake or tsunami alert, a sound and a popup. The text is optional, since 3GPP allows a network not to send the secondary notification.

Radios broadcast each warning on their own, repeating it until it reaches its number of broadcasts or Ella Core cancels it. Ella Core does not resend a warning on a schedule. It sends it once to every online radio that serves its tracking areas, and again to a radio that reports a PWS restart, since that radio has lost its warnings. A radio that connects after the warning was created does not receive it.

Ella Core marks every warning as concurrent, so a radio broadcasts several warnings at once instead of replacing one with the next.

In a cluster, each node sends the warning to the radios connected to it.
