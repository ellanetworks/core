# v1.24

Breaking changes

This release contains breaking changes. Review the Breaking changes section below before upgrading, and follow the [upgrade guide](https://docs.ellanetworks.com/core/how_to/upgrade/index.md).

- **Release date**: December 7, 2026
- **GitHub release**: [v1.24.0](https://github.com/ellanetworks/core/releases/tag/v1.24.0)

## New features

- **Encryption at rest**: Ella Core encrypts subscriber keys, the operator code, home network private keys and its own secrets before writing them to disk. The encryption key lives in a key file or on an HSM. See [Encryption at Rest](https://docs.ellanetworks.com/core/explanation/encryption_at_rest/index.md).
- **Emergency calls**: Ella Core carries emergency calls over 4G and 5G to the IMS. Mark a data network as `emergency` to serve them. See [Emergency Services](https://docs.ellanetworks.com/core/explanation/emergency_services/index.md).

## Maintenance

- **OpenShift certified**: Ella Core is Red Hat OpenShift certified.
- **Post-quantum cryptography**: The API and the SEPP use post-quantum key exchange.
- Native XDP on bonded interfaces.
- Reorganized dashboard.
- Security hardening.
- Bug fixes
- Dependency updates

## Breaking changes

- **Encryption at rest**: On Kubernetes, create the `ella-core-encryption` Secret before upgrading. Ella Core refuses to start if its API TLS key is readable by other users. New backups cannot be restored without the encryption key. See the [upgrade guide](https://docs.ellanetworks.com/core/how_to/upgrade/index.md).
- Policy ARP ranges from 2 to 15. ARP 1 is reserved for emergency sessions, and existing policies with ARP 1 are moved to ARP 2.
- Release binaries no longer carry the version in their name, ex. `ella-core-linux-amd64.tar.gz`.

If you depend directly on the API, you may need to adapt your integration.

## Patch releases

### v1.24.2

- **Release date**: December 10, 2026
- **GitHub release**: [v1.24.2](https://github.com/ellanetworks/core/releases/tag/v1.24.2)

#### Bug fixes

- Derive KgNB at Initial Context Setup from the uplink NAS COUNT of the message that started the connection, fixing a stale security key after a signalling Service Request ([#2003](https://github.com/ellanetworks/core/pull/2003))
- Harden API input validation and metrics labels ([#2002](https://github.com/ellanetworks/core/pull/2002))

### v1.24.1

- **Release date**: December 10, 2026
- **GitHub release**: [v1.24.1](https://github.com/ellanetworks/core/releases/tag/v1.24.1)

#### Bug fixes

- Release the UE context when a UE deregisters from both 3GPP and non-3GPP access ([#1989](https://github.com/ellanetworks/core/pull/1989))
- Set the default policy ARP to 9 ([#1989](https://github.com/ellanetworks/core/pull/1989))
- Encode PLMN IDs with 3-digit MNCs in NGAP and S1AP byte order ([#2000](https://github.com/ellanetworks/core/pull/2000))

#### Maintenance

- eBPF datapath hardening ([#1992](https://github.com/ellanetworks/core/pull/1992))
- Dependency updates
