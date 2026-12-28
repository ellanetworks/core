# v1.25

Breaking changes

This release contains breaking changes. Review the Breaking changes section below before upgrading. For clusters, follow the [upgrade guide](https://docs.ellanetworks.com/core/how_to/upgrade/index.md).

- **Release date**: December 22, 2026
- **GitHub release**: [v1.25.0](https://github.com/ellanetworks/core/releases/tag/v1.25.0)

## New features

- **IoT**: Ella Core serves LTE-M (Cat-M) and NB-IoT devices over 4G and 5G. Devices can use power saving mode and extended DRX to save battery, and send small amounts of IP data inside NAS signalling without a radio bearer. See [IoT](https://docs.ellanetworks.com/core/explanation/iot/index.md).
- **100 Gbps+**: Ella Core forwards well over 100 Gbps of traffic on a single VM, ex. 230 Gbps on an AWS `c8gn.24xlarge`. See the [performance reference](https://docs.ellanetworks.com/core/reference/performance/index.md).
- **Network events by subscriber**: Network events are tagged with the subscriber's IMSI. Filter them by subscriber in the UI and the API.

## Maintenance

- **Simpler IMS management**: Create a service profile by picking a service (MCPTT or SMS over IP) and an application server, and see the IMS registration status for voice, MCPTT and SMS on the subscriber page.
- Fixed 4G authentication on networks with a 3-digit MNC, a regression introduced in v1.24.1.
- BGP hardening: stricter route filtering, learned routes are no longer advertised to other peers, peers are limited to 1000 IPv4 and 1000 IPv6 routes, and passwords over 80 bytes (the Linux TCP-MD5 limit) are rejected.
- New guide to [give radios internet access](https://docs.ellanetworks.com/core/how_to/give_radios_internet_access/index.md) through the Ella Core host.
- More consistent UI layout.
- Bug fixes
- Dependency updates

## Breaking changes

- The `initialFilterCriteria` field of IMS service profiles is now a TS 29.228 XML string instead of a JSON array.
- On the network interfaces endpoint, `n2.port` is replaced by `n2.ngap_port` and `n2.s1ap_port`.

If you depend directly on the API, you may need to adapt your integration.
