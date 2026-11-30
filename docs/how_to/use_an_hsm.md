---
description: Step-by-step instructions to keep the encryption key of Ella Core on a hardware security module.
---

# Use an HSM

Keep the [encryption key](../explanation/encryption_at_rest.md) on a hardware security module (HSM), so that it never leaves the device. Here we use a YubiHSM 2 on each node, but any PKCS#11 HSM works.

Follow these steps before starting Ella Core for the first time. To move a running deployment to an HSM, see [Change the Encryption Key](change_the_encryption_key.md).

## Prerequisites

- Ella Core installed with the [Binary](install.md) method, on every node.
- A YubiHSM 2 plugged into every node.
- The [YubiHSM 2 SDK](https://developers.yubico.com/YubiHSM2/Releases/) installed on every node: `yubihsm-shell` and the `yubihsm_pkcs11.so` library.

Replace `password` with the password of your HSM's authentication key `1`.

## 1. Create the key

On node 1, create an RSA key on the HSM:

```shell
yubihsm-shell -C yhusb:// -p password -a generate-asymmetric-key \
  -i 0x0100 -l ella-core -d 1 -A rsa3072 -c decrypt-oaep,exportable-under-wrap
```

For a standalone node, go to step 3.

## 2. Copy the key to the other nodes

In a cluster, every node's HSM holds the same key.

On node 1, create a wrap key, and export the key under it:

```shell
yubihsm-shell -C yhusb:// -p password -a get-pseudo-random --count=32 --out=wrap.key
yubihsm-shell -C yhusb:// -p password -a put-wrap-key \
  -i 0x0200 -l ella-core-wrap -d 1 -c export-wrapped,import-wrapped \
  --delegated=decrypt-oaep,exportable-under-wrap --in=wrap.key
yubihsm-shell -C yhusb:// -p password -a get-wrapped \
  --wrap-id=0x0200 --object-id=0x0100 -t asymmetric-key --out=ella-core.yhw
```

Copy `wrap.key` and `ella-core.yhw` to every other node. On each of them, import the wrap key, then the key:

```shell
yubihsm-shell -C yhusb:// -p password -a put-wrap-key \
  -i 0x0200 -l ella-core-wrap -d 1 -c export-wrapped,import-wrapped \
  --delegated=decrypt-oaep,exportable-under-wrap --in=wrap.key
yubihsm-shell -C yhusb:// -p password -a put-wrapped --wrap-id=0x0200 --in=ella-core.yhw
```

Keep a copy of `wrap.key` and `ella-core.yhw` offline, to add nodes later, and delete them from the nodes.

## 3. Store the HSM PIN

On every node, store the HSM's PIN in a file that Ella Core can read:

```shell
echo -n '0001password' | sudo install -D -m 0600 /dev/stdin /etc/ella-core/hsm.pin
```

The PIN is the ID of the authentication key, in 4 hexadecimal digits, followed by its password.

## 4. Configure the HSM's library

On every node, configure the library for a YubiHSM 2 on USB:

```shell
echo "connector = yhusb://" | sudo tee /etc/ella-core/yubihsm_pkcs11.conf
```

## 5. Configure Ella Core to use the HSM

On every node, add the `encryption` block to `core.yaml`:

```yaml
encryption:
  key:
    type: pkcs11
    pkcs11:
      library: /usr/lib/x86_64-linux-gnu/pkcs11/yubihsm_pkcs11.so
      token-label: YubiHSM
      pin-file: /etc/ella-core/hsm.pin
      key-label: ella-core
      mechanism: rsa-oaep
```

## 6. Start Ella Core

On every node, start Ella Core with the library's configuration in its environment:

```shell
sudo YUBIHSM_PKCS11_CONF=/etc/ella-core/yubihsm_pkcs11.conf ./core --config core.yaml
```

For a cluster, then follow [Deploy a High Availability Cluster](deploy_ha_cluster.md).

## 7. Verify

Ella Core logs `Encryption keys unlocked`, with the HSM key in `key`, such as `ella-core/eb17800de3a5eb9f`.

The `encryption` check of [`GET /api/v1/readyz`](../reference/api/status.md#check-readiness) passes.
