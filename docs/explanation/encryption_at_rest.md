---
description: What Ella Core encrypts on disk, where its encryption key lives, and what that protects against.
---

# Encryption at Rest

Ella Core encrypts subscriber credentials and its own secrets before writing them to disk. Encryption is always on, and needs no action.

## What is encrypted

| Encrypted | Not encrypted |
| --- | --- |
| Subscriber keys (K) and OPc values | IMSIs, sequence numbers, profiles, policies, and the rest of the configuration: Ella Core searches and acts on them |
| The operator code (OP) | User passwords, API tokens and session tokens: stored as one-way hashes, never readable |
| The home network private keys, for SUCI | The API TLS key and the cluster TLS keys: files on disk, which Ella Core refuses to use when other users can read them |
| The key that signs logins, the key that joins nodes, and the single sign-on client secret | Certificates and trust anchors: they are public |
| The SEPP CA key and the SEPP identity keys, for roaming | Radio events, flow reports, usage and audit logs |
| BGP peer passwords | |

Each value is encrypted with AES-256-GCM, under its own key, and bound to the row and column it belongs to: a value copied to another row cannot be decrypted.

Ella Core does not encrypt the whole database. Encrypt the disk or volume to protect the rest.

## The encryption key

One key protects everything, on every node of a cluster. It lives in one of two places:

- **A key file.** On a snap, binary or Docker install, Ella Core creates it next to the database. On Kubernetes, it comes from a Secret you create.
- **An HSM.** The key never leaves the device. See [Use an HSM](../how_to/use_an_hsm.md). HSMs are supported on binary installs only.

Where the key lives sets what the encryption protects against:

| Key | Protects the secrets in |
| --- | --- |
| Key file next to the database (default) | Backups, support bundles, and copies of the database file |
| Key file on another mount, or a Kubernetes Secret | The above, and a stolen data volume |
| HSM | The above, and a stolen disk, without the HSM |

None of them protects against an attacker who controls a running node: Ella Core must decrypt the secrets to authenticate subscribers. Decrypted secrets are in memory while in use. Ella Core erases its keys from memory after use and disables core dumps, but cannot guarantee that every copy of a decrypted value is erased.

In a cluster, a node that joins receives the key file from the leader, over the cluster's mutual TLS. An HSM key is never sent: every node's HSM holds the same key before it joins, and a node with another key cannot join.

## Backups

Secrets in a backup are encrypted, and the backup never holds the key. Without the key, a backup cannot be restored: keep a copy of it, apart from the backups. IMSIs, users and settings in a backup are not encrypted. See [Backup and Restore](../how_to/backup_and_restore.md).

A restore re-encrypts the backup's secrets under the cluster's current keys, and keeps those keys: restoring a backup never brings back old keys, nor a key that the cluster no longer uses. A backup taken before a [key change](#rotating-and-changing-the-key), or on another cluster, needs its key, configured as the previous key for the restore. A backup from another cluster is recorded in the audit log, as it replaces the cluster's subscribers and settings with those of another deployment. A backup taken before encryption at rest has its secrets encrypted during the restore.

Backups never hold the entries that let the nodes of a cluster adopt a rotated data key without the cluster key.

## Locked nodes

A node that cannot use the key when it starts, because its HSM is unplugged or its key file is wrong, is locked. It stays in the cluster, keeps its copy of the data, and never becomes the leader. Subscribers cannot authenticate on it, and users cannot log in to it. Sessions already established keep forwarding traffic. It unlocks on its own once the key is back.

A running node keeps its data keys in memory: a key file or HSM that is briefly unavailable does not stop it.

A locked node fails the `encryption` [readiness check](../reference/api/status.md#check-readiness). The **Cluster** page shows it as **Locked**, and the [cluster members API](../reference/api/cluster.md#list-cluster-members) returns `locked: true`.

## Rotating and changing the key

- [Rotating](../reference/api/encryption.md) creates new keys. Older values are re-encrypted with them in the background, then the old keys are deleted.

  Some secrets, such as BGP passwords, are stored on each node and not replicated. Each node re-encrypts its own and reports the oldest key they still use (`localTerm` in the [cluster members API](../reference/api/cluster.md#list-cluster-members)). An old key is deleted only once every member is past it, so a node that was down during a rotation can still read its secrets when it returns. A member that never comes back keeps the old keys alive: [remove it](../reference/api/cluster.md#remove-a-cluster-member) to let them be deleted. Values that cannot be decrypted, such as corrupt rows, do not keep a key alive: they are already unreadable.
- [Changing the key](../how_to/change_the_encryption_key.md), for example from a key file to an HSM, is done one node at a time, without downtime. It also rotates.

Removing a node from a cluster needs no key action. If a node is compromised, change the key: the node holds a copy of it.

## Upgrading an existing install

An install upgraded from a release without encryption at rest is migrated automatically. The migration starts once every node of the cluster runs the new release, and goes through two states.

**Migrating.** The leader creates the encryption keys, and the key file unless it exists. The other nodes have no key file yet: each fetches it from the leader, over the cluster's mutual TLS, as a joining node would. From then on, every new write is encrypted, and a write prepared just before, still in plaintext, is refused and retried encrypted. In the background, the leader encrypts the existing values, a batch at a time. The job finds the values still in plaintext by looking at them, not by remembering where it stopped, so a new leader picks it up where the old one left off. Each node encrypts its own BGP passwords, which are not replicated. Rotation is refused while the cluster migrates.

The leader then decrypts every value once, to verify it. The migration completes only when no value is left in plaintext, every value decrypts, and every member has encrypted its own BGP passwords. Until then, the plaintext copies stay where they are: they are the only copy of a value that did not encrypt correctly. A value that fails the check is logged with its table and row, and counted in `app_encryption_verification_failures`; the leader checks again every 10 minutes. A member that is down holds the migration back until it returns or is removed from the cluster, as it holds back the deletion of old keys.

**Enabled.** Encryption is complete. Each node then deletes the plaintext copies left in its own files: its Raft log, which it truncates and rewrites into a new file, the free pages of its database and its write-ahead log, which it vacuums, its snapshot copies, and a `restore.bundle` left next to the database. It records that it did, and does it again after installing a snapshot from the leader, as the snapshot may hold the leader's free pages. A node that is down at that time does it when it starts.

A node that already holds a key file other than the cluster's is locked: Ella Core never replaces a key that may protect other data. Once that file is deleted, the node fetches the cluster's key. An HSM key is never sent: a node whose HSM does not hold the cluster's key is locked.

The migration cannot be undone: a migrated node cannot be downgraded to a release without encryption at rest. Backups taken before the upgrade stay unencrypted, and their secrets are encrypted when they are restored. A backup taken before the upgrade and restored offline, from a `restore.bundle`, migrates again, as an upgraded install.

## Compliance with 3GPP security assurance

| Requirement | How Ella Core meets it |
| --- | --- |
| TS 33.117 §4.2.3.2.3: systems that need identification and authentication data in the clear "shall not store this data in the clear, but scramble or encrypt it by implementation-specific means" | K, OPc, OP and the home network private keys are encrypted at rest, in the database, in the Raft log and snapshots, and in backups. |
| TS 33.117 §4.2.3.2.3: "For sensitive data in (persistent or temporary) storage read access rights shall be restricted" | Ella Core refuses to start when its key file, HSM PIN file or TLS keys are readable by other users. |
| TS 33.501 §5.8.1: the long-term keys "shall be protected from physical attacks and shall never leave the secure environment of the UDM/ARPF unprotected" | K and OPc are encrypted everywhere outside Ella Core's memory. With an HSM, a stolen disk does not reveal them. The mechanism is left to implementation (NOTE 1, NOTE 2). |
| TS 33.501 §5.8.2: the home network private key "shall be protected from physical attacks in the UDM" | Encrypted at rest, as the long-term keys. |

### Reading credentials back

Ella Core keeps the subscriber credentials and the home network private keys readable through the [API](../reference/api/subscribers.md#get-subscriber-credentials) and the UI, to provision SIM cards and move subscribers between systems. This deviates from TS 33.117 §4.2.3.2.2, which allows no function that reveals keys in the clear to administrators "when the system is not under maintenance", and from TS 33.501 §5.8.1.

Reading them is a permission of its own, held by Admin and Network Manager users, and every read is recorded in the audit log, with who read it and from where.

## The SEPP CA key

GSMA FS.34 §4.4.2.2 requires that "the CA private key shall be protected more rigorously than other keys", and Annex A.2 advises creating and storing the CA keys in an HSM.

Ella Core generates a SEPP CA for the cluster. Its key is encrypted at rest, as every other secret, but is used in software, on every node. For a CA key held in an HSM, issue the SEPP certificates from your own CA and import them on each node: see [Import a SEPP Certificate](../reference/api/integrations.md#import-a-sepp-certificate).
