# Advertising and receiving routes via BGP

## What is BGP?

BGP is a protocol that allows exchanging routing information between autonomous systems.

## When is BGP needed?

Subscribers receive IPs from the data network pool. When NAT is not used, the external network needs to know how to route packets back to the subscriber through Ella Core. BGP can be needed in enterprise deployments where routable subscriber IPs are required.

## How does BGP work in Ella Core?

### Advertise subscriber routes

Ella Core embeds a BGP speaker that automatically advertises a `/32` (IPv4) or `/64` (IPv6) route for each active subscriber:

1. A subscriber establishes a session and receives an IP address (e.g. `10.45.0.3`).
2. Ella Core announces the route `10.45.0.3/32` to all configured BGP peers, with the N6 interface address as the next-hop.
3. Upstream routers install the route, and return traffic flows through the N6 interface to Ella Core, which delivers it to the subscriber over GTP-U.
4. When the session is released, Ella Core withdraws the route.

This means routing state always reflects the set of currently connected subscribers with no manual intervention.

Framed routes are advertised the same way, from the node anchoring the session, and withdrawn on release.

The next hop is always the default N6 interface address, so Ella Core advertises only the subscribers whose traffic leaves through that interface: not the IPv4 addresses of subscribers behind NAT, and not the addresses of subscribers on another network instance.

### Receive routes from BGP peers

Ella Core receives routes from BGP peers and installs them into the kernel routing table. This allows operators to manage routes (e.g., a default route via an upstream router) through BGP instead of static routes.

Each peer may advertise up to **1,000 IPv4 unicast prefixes and 1,000 IPv6 unicast prefixes**. These received-prefix limits include routes rejected by Ella Core's import policy or safety filter and apply even when kernel route learning is disabled. Exceeding either limit shuts down the entire peer session and removes its received routes. The peer remains down until explicitly recreated or the BGP speaker is restarted.

Separately, Ella Core installs at most **1,000 routes per peer across both address families**. This limit also applies when an installed route changes owners. Eligible installed routes retain priority over new destinations when the kernel limit is reached.

### In an HA cluster

Each node runs its own BGP speaker and advertises `/32` (IPv4) or `/64` (IPv6) prefixes for the sessions it currently hosts. See [High Availability](high_availability.md) for the broader cluster model.
