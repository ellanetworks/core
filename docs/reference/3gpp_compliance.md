---
description: The 3GPP procedures, interfaces, and capabilities Ella Core implements.
---

# 3GPP Compliance

Ella Core implements 3GPP-standard interfaces for signalling.

!!! note

    Open an [enhancement proposal](https://github.com/ellanetworks/core/issues/new?template=enhancement_proposal.yml) if you notice a 3GPP-compliance gap or require a new capability for a production deployment.

## Supported

### Interfaces

| Interface | Transport |
| --------- | --------- |
| Cx | Diameter over SCTP or TCP |
| N1 | NAS, over N2 |
| N2 | NGAP over SCTP |
| N3 | GTP-U over UDP (IPv4 and IPv6) |
| N6 | IP |
| N32 | HTTP/2 over TLS |
| Rx | Diameter over SCTP or TCP |
| S1-MME | S1AP over SCTP |
| S1-U | GTP-U over UDP (IPv4 and IPv6) |
| S6a | Diameter over SCTP |
| S6c | Diameter over SCTP; over SCTP or TCP with the IMS |
| SGd | Diameter over SCTP; over SCTP or TCP with the IMS |
| Sh | Diameter over SCTP or TCP |
| SGi | IP |

Ella Core is a single binary and does not expose internal 3GPP interfaces. See [Architecture](../explanation/architecture.md).

### Registration and mobility

- **Registration.** 4G: attach, detach, and normal and periodic tracking area update. 5G: initial, mobility, and periodic registration, and UE- and network-initiated deregistration.
- **Service request.** An idle UE returns to connected mode to resume its session.
- **Paging.** Ella Core pages an idle UE when downlink data arrives for it.
- **Handover.** 4G: S1 handover, and X2 handover via the Path Switch procedure. 5G: Xn handover, and N2 handover between radios served by Ella Core.
- **4G/5G interworking.** A device moving between 4G and 5G keeps its IP address and its session.

### Sessions

Ella Core carries IP data sessions for 4G and 5G subscribers.

- **Session management.** 4G PDN connectivity and 5G PDU sessions: establishment, modification, and release, including network-requested procedures.
- **Session types.** IPv4, IPv6, and IPv4v6.
- **QoS.** A default QoS flow (5G) or default bearer (4G) per session, with the 5QI/QCI, ARP priority level, and pre-emption capability and vulnerability of the session's policy.
- **DSCP marking.** The UPF sets the DSCP of the outer IP header of downlink GTP-U packets on N3/S1-U.
- **IP fragmentation.** The UPF reassembles fragmented GTP-U packets from the radio, and fragments downlink GTP-U packets larger than the N3/S1-U MTU (TS 29.281 §4.2).
- **Dynamic PCC rules.** GBR and non-GBR rules from the PCRF/PCF. A rule with the 5QI/QCI and ARP of the default QoS flow or bearer is carried on it; other rules get dedicated QoS flows (5G) or dedicated bearers (4G), up to 4 per session. A change of a rule's ARP modifies its QoS flow or bearer in place. The [Subscribers API](api/subscribers.md#bearers) lists each session's QoS flows or bearers.

### Security

- **Procedures.** Identity, authentication, and security mode control.
- **Authentication.** EPS-AKA on 4G, 5G-AKA on 5G.
- **Subscriber identity concealment.** SUCI with the null scheme, Profile A, and Profile B, on 5G.
- **Ciphering and integrity.** The null, SNOW 3G, and AES algorithms: EEA0/1/2 and EIA0/1/2 on 4G, NEA0/1/2 and NIA0/1/2 on 5G.
- **Credentials at rest.** K, OPc, OP and the home network private keys are encrypted at rest (TS 33.117 §4.2.3.2.3, TS 33.501 §5.8.1, §5.8.2). For protection from physical attacks, keep the encryption key on an [HSM](../how_to/use_an_hsm.md). See [Encryption at Rest](../explanation/encryption_at_rest.md).

### SMS

- **SMS over NAS.** 4G (SMS in MME) and 5G.
- **Mobile-originated and mobile-terminated SMS.** Relayed to and from external SMSCs over SGd.
- **HSS for the SMSC.** Send Routing Info for SM, Report SM Delivery Status, and Alert Service Centre over S6c.
- **HSS for the IP-SM-GW.** IP-SM-GW registration by Sh-Update of SMS registration info. Send Routing Info for SM proxied to the registered IP-SM-GW over S6c.

### Voice and IMS services

- **IMS voice and video.** VoLTE on 4G and VoNR on 5G, with an external IMS. EPS fallback from 5G to 4G.
- **MCPTT.** On-network MCPTT on 4G and 5G, with an external IMS and MCPTT server. QCI/5QI 69 for signalling, 65 for calls, and the Rx MCPTT priority feature.
- **HSS for the IMS.** User authorization, server assignment, location info, multimedia authentication, registration termination, and push profile over Cx.
- **User profile.** Two implicit registration sets per subscriber with an MSISDN (MMTel and MCPTT), a service profile with initial filter criteria per set, and distinct and wildcarded Public Service Identities per application server.
- **PCRF for the IMS.** AA, re-auth, session termination, and abort session over Rx, with GBR QoS for voice, video, and MCPTT.

### Roaming

Ella Core is a visited network for subscribers of roaming partners, with local breakout. See [Roaming](../explanation/roaming.md).

- **SEPP.** N32-c and N32-f with TLS security.
- **5G.** Authentication, registration, and subscription data with the home network, and Steering of Roaming.
- **4G.** S6a with the home HSS, directly or through a Diameter Edge Agent.
- **Local breakout.** When the home subscription allows it.
- **4G/5G interworking.** For roamers of partners with both a 4G and a 5G agreement.

### LTE-M (Cat-M)

LTE-M (Cat-M) devices on 4G, and on 5G through an ng-eNB.

- **LTE-M.** The RAT type reported to the home network is LTE-M when the radio indicates an LTE-M device.
- **Power saving mode.** 4G: T3324 and extended T3412 (TS 24.301 §5.3.11). 5G: MICO mode, with T3324 and the requested T3512 (TS 24.501 §5.3.6). Ella Core grants the values the device requests, except while it has an emergency session. Ella Core does not page a device in power saving mode.
- **Extended DRX.** E-UTRA eDRX (TS 24.301 §5.3.12, TS 24.501 §5.3.16). Ella Core grants the values the device requests, and sends them to the radio in Paging.
- **Enhanced coverage.** CE mode A and B. CE mode B is restricted for voice-centric devices. The extended NAS timers of WB-S1/CE mode apply to devices that support CE mode B. The extended NAS timers of WB-N1/CE mode apply to devices whose CE mode B is not restricted. Ella Core replays the coverage level reported by the radio in Paging.

### Control plane CIoT optimisation

User data over NAS on 4G and 5G, for NB-IoT and LTE-M devices. See [Cellular IoT](../explanation/cellular_iot.md).

- **Negotiation.** Ella Core accepts control plane CIoT optimisation when the device supports it and either prefers it or cannot send data over S1-U or N3 (TS 24.301 §5.5.1.2.4, TS 24.501 §5.5.1.2.4). Sessions are then control plane only (TS 24.301 §5.3.15, TS 24.501 §5.3.21).
- **4G.** ESM DATA TRANSPORT, and CONTROL PLANE SERVICE REQUEST with an ESM message container (TS 24.301 §5.6.1, §6.6.4).
- **5G.** UL and DL NAS TRANSPORT with CIoT user data (TS 24.501 §5.4.5), and CONTROL PLANE SERVICE REQUEST with a CIoT small data container or NAS message container (TS 24.501 §5.6.1).
- **Paging.** Downlink data for an idle device is buffered and delivered once the device answers paging.
- **Release assistance indication.** Ella Core releases the connection when the device expects no further data, or after the next downlink when it expects a single downlink packet. The radio receives a Connection Establishment Indication when the connection is released without a Service Accept (TS 23.401 §5.3.4B.2, TS 23.502 §4.24.1).
- **Security.** The Control Plane Service Request is integrity protected and partially ciphered (TS 24.301 §4.4.5, TS 24.501 §4.4.6).
- **QoS.** Control plane only sessions carry their default bearer or QoS flow only.

### Location (beta)

Cell identity and E-CID positioning: LPPa on 4G, NRPPa on 5G. GNSS positioning in standalone mode: LPP on 4G and 5G. See the [Location API](api/location.md).

## Limitations

- **No home-routed roaming.** Ella Core supports inbound roaming with local breakout only.
- **IP data only for Cellular IoT.** Ella Core does not support user plane CIoT optimisation, non-IP data delivery, header compression, serving PLMN rate control, or attach without PDN connection.
