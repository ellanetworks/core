---
description: Advertise subscriber routes with BGP
---

Ella Core includes an embedded BGP speaker that advertises `/32` (IPv4) or `/64` (IPv6) routes for each active subscriber. This guide walks through enabling BGP, adding a peer, and verifying the configuration.

!!! note "NAT must be disabled"
    Ella Core does not advertise the IPv4 addresses of subscribers on a data network with NAT, nor the addresses of subscribers on a network instance other than `default`. Disable NAT on the data networks to advertise, in the **Slices** section of each data network's page, before proceeding.

## Enable BGP

1. Open the Ella Core UI and navigate to **Networking > BGP**.
2. Edit the BGP settings:
     - **Local AS**: Your autonomous system number (e.g. `64512`).
     - **Router ID**: A unique IPv4 address identifying this BGP speaker. Leave it empty to use the N6 interface current IPv4 address (e.g. `192.168.5.10`).
     - **Listen Address**: The address and port to listen on (default `:179`). Leave the address empty to accept sessions on every interface, or set one to restrict the speaker to it. Change the port only if you need BGP on a non-standard one. When VRFs are in use, this address also scopes peer connections: set it to an address on a VRF-enslaved interface and both the listener and all peers are bound to that VRF; leave it empty and both follow the N6 interface's VRF.
3. Click **Save**.
4. Toggle **BGP** to **ON**.

## Add a BGP peer

1. In the **Networking > BGP** tab, scroll to the **Peers** section.
2. Click **Create**.
3. Fill in the peer details:
      - **Address**: The IP address of the upstream router (e.g. `192.168.5.1` or `2001:db8::1`).
      - **Remote AS**: The AS number of the peer (e.g. `64513`).
     - **Hold Time**: BGP hold timer in seconds (default `90`). The keepalive interval is derived as hold time / 3 per RFC 4271.
     - **Password** (optional): MD5 authentication password. Must match the peer's configuration.
     - **Description** (optional): A label for the peer.
4. Click **Create**.

## Verify advertised routes

View the advertised subscriber routes in the **Advertised Routes** table. The next-hop is always the N6 interface address.

## Configure the upstream router

Ella Core advertises routes, and can receive them from peers via each peer's import prefixes. You still need to configure the upstream router to:

1. Peer with Ella Core (matching the AS number and address configured above).
2. Accept all routes for subscriber data networks (e.g. `192.168.0.0/24` or `2001:db8::/32`)
3. Accept framed-route prefixes, if any are configured (e.g. `192.168.60.0/24`).

Consult your router's documentation for BGP peering configuration.

## Recover from a received-prefix limit

A peer with state `prefix-limit-exceeded` advertised more than 1,000 prefixes in either IPv4 unicast or IPv6 unicast. Routes rejected by Ella Core's import prefixes still count toward this limit.

1. Reduce the routes advertised by the upstream router to no more than 1,000 per address family.
2. Delete and recreate the affected peer, preserving its import prefixes and other settings. Alternatively, toggle BGP off and on to restart all peer sessions.
3. Verify that the peer returns to `established`.

!!! note
    All steps in this guide can also be performed via the REST API. See the [BGP API reference](../reference/api/networking.md#bgp) for details.
