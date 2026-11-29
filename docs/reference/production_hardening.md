---
description: Reference for operating Ella Core in production.
---

# Production Hardening

This reference document provides guidelines for operating Ella Core in a production environment.

## Recommendations

- **Deploy on a production-grade system**. Ensure your system meets the [production requirements](system_reqs.md).
- **Deploy with the snap**: Use the [Snap installation method](../how_to/install.md#snap-recommended) to deploy Ella Core.
- **Isolate network interfaces**: Use separate network interfaces for N2, N3, N6, and API traffic.
- **Protect the radio backhaul**: Carry backhaul traffic over a physically secured network or an IPsec tunnel between the radios and a security gateway.
- **Secure roaming**: Restrict N32 and S6a to your roaming partners, and use SEPP certificates issued by your CA.
- **Use TLS**: Configure TLS for the API interface in the configuration file. Use certificates from a trusted Certificate Authority (CA).
- **Use the fastest attach mode the interfaces allow**: set `datapath.attach-mode` to `xdp-native` where the driver supports it.
- **Set logging level to info**: Configure system logging level to `info`.
- **Disable telemetry**: Disable telemetry in the configuration file.
- **Keep the encryption key apart from the data**: Store the [encryption key](../explanation/encryption_at_rest.md) on another mount than the database, in a Kubernetes Secret, or on an [HSM](../how_to/use_an_hsm.md).
- **Keep an offline copy of the encryption key**: Store it apart from the backups. See [Backup and Restore](../how_to/backup_and_restore.md#back-up-the-encryption-key).
- **Encrypt the disk**: Ella Core encrypts secrets, not the whole database.
- **Back up the database**: Back up the database file on a **daily** basis. Retain backups for at least **7 days**.
- **Monitor metrics and logs**: Operate an external Observability stack to collect and visualize metrics and logs exposed by Ella Core.
