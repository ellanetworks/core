# IMS Integration

Ella Core lets subscribers make voice and video calls over 4G (VoLTE) and 5G (VoNR). Calls are handled by an external IP Multimedia Subsystem (IMS), and Ella Core provides the subscriber data and the Quality of Service (QoS) the IMS needs. The same integration serves other IMS services, such as Mission Critical Push To Talk (MCPTT).

## What is an IMS?

An IMS is the system that sets up and routes calls in a mobile network. Phones talk to it using SIP, over a regular data session. Its main components are Call Session Control Functions (CSCFs):

- **P-CSCF (Proxy)**: The phone's first point of contact with the IMS.
- **I-CSCF (Interrogating)**: Finds the S-CSCF serving a subscriber.
- **S-CSCF (Serving)**: Registers subscribers and routes their calls.

Ella Core works with any 3GPP-compliant IMS. It has been validated against:

- [Ella IMS](https://docs.ellanetworks.com/ims/)
- [Kamailio](https://github.com/kamailio/kamailio), which has [known deviations from 3GPP and IETF specifications](https://github.com/kamailio/kamailio/issues/5027)
- [OpenSIPS](https://github.com/OpenSIPS/opensips), which has [known deviations from 3GPP and IETF specifications](https://github.com/OpenSIPS/opensips/issues/4386)

Ella Core and the IMS

## The role of Ella Core

Ella Core plays two roles for the IMS, both over Diameter:

| Role       | Interface | Used for                                                                                                                    |
| ---------- | --------- | --------------------------------------------------------------------------------------------------------------------------- |
| HSS        | Cx        | Subscriber identities, authentication, the S-CSCF assigned to each subscriber, and the application servers that serve them. |
| PCRF / PCF | Rx        | QoS for the media of each call.                                                                                             |

Both interfaces are used for 4G and 5G subscribers. The IMS connects to Ella Core's Diameter interface, over SCTP or TCP.

The IMS may address its requests to Ella Core's Diameter realm, `epc.mnc<MNC>.mcc<MCC>.3gppnetwork.org`, or to its IMS home domain.

### Allowed IMS peers

A peer matches an allowed IMS peer when it connects from one of its source addresses and, when set, gives its Origin-Host and realm. Matching peers are shown as IMS peers.

**Restrict to Allowed Peers**, in **Integrations › IMS**, decides who may connect:

- **Off** (the default): any Diameter peer may connect.
- **On**: Ella Core rejects the peers that match none, and every peer while no allowed IMS peer is configured. Deleting allowed IMS peers never lets other peers back in.

A peer declares its own Origin-Host and realm, so they identify it but do not prove who it is. Only the source address, and IPsec or TLS between your networks, keep other hosts out. This is why every allowed IMS peer needs at least one source address: an accepted peer can ask Ella Core, as the HSS, for subscribers' IMS authentication data.

## IMS data networks

An IMS data network carries the phones' SIP signalling and call media. Any data network can be marked as IMS; there can be several, for example `ims` for phones and a separate one for mission critical devices.

- **P-CSCF discovery**: When a phone opens a session on an IMS data network, Ella Core gives it the P-CSCF addresses configured in the IMS settings, of the IP version the phone requested. A changed list applies to new IMS sessions.
- **Signalling QoS**: The session's default QoS uses 5QI / QCI 5, the standard class for IMS signalling, or 69 for mission critical signalling.
- **No NAT**: Traffic on an IMS data network is never translated, so the IMS can reach phones at their own IP address.
- **UE-to-UE**: Traffic between two phones on an IMS data network is always switched locally, so calls between them work without going out N6.

## IMS identities

Ella Core derives each subscriber's IMS identities from its existing data.

| Identity                        | Registration set | Format                                             | Example                                                   |
| ------------------------------- | ---------------- | -------------------------------------------------- | --------------------------------------------------------- |
| Private identity (IMPI)         |                  | `<imsi>@<IMS home domain>`                         | `001010100007487@ims.mnc001.mcc001.3gppnetwork.org`       |
| Public identity (IMPU), default | MMTel            | `sip:+<msisdn>@<IMS home domain>`                  | `sip:+15551230001@ims.mnc001.mcc001.3gppnetwork.org`      |
| Public identity (IMPU)          | MMTel            | `tel:+<msisdn>`                                    | `tel:+15551230001`                                        |
| Public identity (IMPU), barred  | MMTel            | `sip:<imsi>@ims.mnc<MNC>.mcc<MCC>.3gppnetwork.org` | `sip:001010100007487@ims.mnc001.mcc001.3gppnetwork.org`   |
| Public identity (IMPU)          | MCPTT            | `sip:mcptt-<msisdn>@<IMS home domain>`             | `sip:mcptt-15551230001@ims.mnc001.mcc001.3gppnetwork.org` |

### IMS home domain

By default, the IMS home domain is `ims.mnc<MNC>.mcc<MCC>.3gppnetwork.org`, derived from the operator's PLMN ID. It can be set to another domain, e.g. `ims.example.org`, which must then match the home domain of the IMS and of the subscribers' ISIMs. Ella Core keeps accepting the derived domain for the private identity and the barred public identity, which phones with a USIM only build from the PLMN ID. The MSISDN and MCPTT identities exist only in the configured home domain.

Changing the home domain moves the application servers' identities to the new domain. It also de-registers subscribers, and the old domain is no longer served.

The phone's IMS client registers the MMTel identities, for voice and SMS. An MCPTT client registers the MCPTT identity, from the same SIM. Both stay registered only if the phone's IMS client registers with a `reg-id`.

A subscriber without an MSISDN has no usable public identity and cannot make or receive calls.

## Voice support indication

During registration (5G) or attach and tracking area update (4G), Ella Core tells each phone whether IMS voice is supported. Phones rely on it to decide whether to use VoLTE or VoNR, and some phones refuse to stay on a network that does not indicate it.

**Advertise IMS Voice**, in **Integrations › IMS**, controls it:

- **On** (the default): Ella Core indicates IMS voice support to every home phone, whatever the IMS configuration.
- **Off**: Ella Core never indicates it. Turn it off when no IMS serves voice and your phones fall back to another voice service only when IMS voice is not indicated.

A change reaches each phone at its next registration, attach or tracking area update. Inbound [roamers](https://docs.ellanetworks.com/core/explanation/roaming/index.md) are never told IMS voice is supported, since that requires an IMS voice roaming agreement.

Calls work when:

- At least one P-CSCF address is configured.
- The data network named `ims`, the IMS well-known APN that phones use for voice (GSMA IR.92), exists and is marked as IMS, with an IP pool of the same version as one of the P-CSCF addresses.
- The subscriber's profile has a policy on the `ims` data network.
- The subscriber has an MSISDN.

**Integrations › IMS** warns when the IMS configuration is not ready for voice. On the Subscriber page, **Voice** shows the subscriber's voice state and, when voice is off, which condition is missing.

## Application servers and service profiles

Services such as MCPTT run on application servers: SIP servers that the S-CSCF sends some of a subscriber's requests to. Each application server has:

- A **server name**: the SIP URI the S-CSCF sends requests to.
- **Public Service Identities (PSIs)**: the SIP or tel URIs the server hosts, either distinct or wildcarded to cover a range of identities. Requests addressed to a PSI go straight to its application server.

An **IMS service profile** is an ordered list of **initial filter criteria**. A filter criterion sends the requests that match its trigger, such as a SIP method or header, to an application server.

A profile gives its subscribers one service profile for their MMTel identities and one for their MCPTT identity. Without an MCPTT service profile, MCPTT is off.

Changes to service profiles, application servers, or a subscriber's profile reach registered subscribers right away if the S-CSCF supports Cx Push Profile, and at their next re-registration otherwise. Changing or removing a registered subscriber's MSISDN, changing the operator's MCC or MNC or the IMS home domain, or removing the subscriber's access to the IMS de-registers it.

### MCPTT service profile

The MCPTT service profile has two filter criteria, both to the MCPTT server:

1. **Registration**: tells the MCPTT server when a subscriber registers or de-registers. If the MCPTT server can't be reached, the IMS registration still succeeds.
1. **Originating MCPTT sessions**: sends the subscriber's MCPTT calls to the MCPTT server. If the MCPTT server can't be reached, the call fails.

Calls from the MCPTT server to subscribers need no filter criteria.

## Call setup and QoS

1. During call setup, the P-CSCF describes the call's media to Ella Core over Rx: its type, IP addresses, ports, and bandwidth.
1. Ella Core creates a guaranteed bitrate (GBR) QoS flow (5G) or dedicated bearer (4G) for the media, on the phone's IMS session.
1. When the call ends, the P-CSCF closes the Rx session and Ella Core releases the QoS flow or bearer.

| Media                         | 5QI / QCI | ARP priority                              |
| ----------------------------- | --------- | ----------------------------------------- |
| Voice                         | 1         | 2                                         |
| Video                         | 2         | 4                                         |
| MCPTT voice and floor control | 65        | 2 to 8, from the call's Resource-Priority |

### MCPTT calls

An MCPTT call's voice and floor control share one GBR QoS flow or bearer with QCI/5QI 65. The session's default QoS flow or bearer on the MC data network uses its policy's QCI/5QI, 5 or 69.

The call's ARP comes from the Resource-Priority the MCPTT server sets.

| Resource-Priority | ARP priority                                    | Pre-emption capability | Pre-emption vulnerability                              |
| ----------------- | ----------------------------------------------- | ---------------------- | ------------------------------------------------------ |
| `mcpttp.<n>`      | 8 − ⌊n / 2⌋, at least 2, e.g. 2 for `mcpttp.15` | May pre-empt           | Not pre-emptable at priority 2, pre-emptable otherwise |
| `mcpttq.<n>`      | 8 − ⌊n / 2⌋, at least 2                         | Shall not pre-empt     | Not pre-emptable at priority 2, pre-emptable otherwise |
| None              | 8                                               | Shall not pre-empt     | Pre-emptable                                           |

If a radio pre-empts a session's default QoS flow or bearer, the whole session is released. This is why the MC data network's policy is usually not pre-emptable.

## EPS fallback

Some 5G radios are configured not to carry voice calls. When a voice call starts, such a radio refuses the voice QoS flow and moves the phone to 4G, where Ella Core sets up the call's QoS as a dedicated bearer.

## Emergency calls

Emergency calls use the emergency data network instead of the IMS data network. See [Emergency Services](https://docs.ellanetworks.com/core/explanation/emergency_services/index.md).

## In an HA cluster

Each node of a [High Availability](https://docs.ellanetworks.com/core/explanation/high_availability/index.md) cluster is a separate Diameter peer of the IMS.

- **Cx**: Any node can answer. IMS registrations replicate across the cluster.
- **Rx**: Connect the IMS to every node; a call's QoS is set up on the node that holds the phone's session.

## Further reading

- [Integrate with an IMS](https://docs.ellanetworks.com/core/how_to/integrate_with_ims/index.md) — step-by-step guide to connect Ella Core to an IMS.
- [Enable Voice](https://docs.ellanetworks.com/core/how_to/enable_voice/index.md) — step-by-step guide to enable voice and video calls.
- [Enable MCPTT](https://docs.ellanetworks.com/core/how_to/enable_mcptt/index.md) — step-by-step guide to serve MCPTT.
- [Integrations API reference](https://docs.ellanetworks.com/core/reference/api/integrations/#get-the-ims-settings) — P-CSCF addresses, voice status, IMS voice advertisement, IMS home domain, allowed IMS peers, IMS application servers, and IMS service profiles.
- [Profiles API reference](https://docs.ellanetworks.com/core/reference/api/profiles/index.md) — IMS service profiles of each registration set.
- [Subscribers API reference](https://docs.ellanetworks.com/core/reference/api/subscribers/index.md) — IMS identities and registration state.
- [3GPP Compliance](https://docs.ellanetworks.com/core/reference/3gpp_compliance/index.md) — supported Cx and Rx procedures.
