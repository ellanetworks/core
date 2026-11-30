---
description: Step-by-step instructions to replace the encryption key of a running Ella Core deployment, without downtime.
---

# Change the Encryption Key

Replace the [encryption key](../explanation/encryption_at_rest.md) with a new key file, or with a key on an HSM.

In a cluster, restart one node at a time. Before restarting a node, drain it:

1. Open the **Cluster** page on any healthy node other than the one you are about to restart.
2. Click **Drain** next to the node. Wait until its **Drain State** is `drained`.

After the restart:

1. On the **Cluster** page, wait for the node to return to **Healthy**.
2. Click **Resume** next to the node. Wait until its **Drain State** is `active`.

On a standalone node, skip draining and resuming.

=== "Snap"

    ## 1. Create the new key

    ```shell
    openssl rand -base64 32 > encryption-new.key
    ```

    Copy it to every node.

    ## 2. Switch each node

    On each node, one at a time:

    1. Drain the node.
    2. Keep the current key as the previous key, and install the new one:

        ```shell
        sudo mv /var/snap/ella-core/common/data/encryption.key /var/snap/ella-core/common/data/encryption-previous.key
        sudo install -m 0600 encryption-new.key /var/snap/ella-core/common/data/encryption.key
        ```

    3. Add to `/var/snap/ella-core/common/core.yaml`:

        ```yaml
        encryption:
          previous-key:
            file:
              path: /var/snap/ella-core/common/data/encryption-previous.key
        ```

    4. Restart the node:

        ```shell
        sudo snap restart ella-core.cored
        ```

    5. Resume the node.

    Delete `encryption-new.key`.

    ## 3. Verify

    Once every node runs with the new key, the leader logs the audit event `retire_cluster_key`:

    ```shell
    sudo snap logs -n all ella-core.cored | grep retire_cluster_key
    ```

    Until then, the leader logs `The cluster key change waits for members to use <key>`, with the nodes it waits for. A node that stays down blocks the change: [remove it](../reference/api/cluster.md#remove-a-cluster-member) from the cluster.

    ## 4. Remove the previous key

    On each node, one at a time:

    1. Drain the node.
    2. Remove the `encryption` block from `core.yaml`.
    3. Restart the node:

        ```shell
        sudo snap restart ella-core.cored
        ```

    4. Resume the node.
    5. Move `encryption-previous.key` off the node.

    Keep `encryption-previous.key` offline for as long as you keep backups taken before the change. Restoring them needs it.

=== "Binary, to an HSM"

    ## 1. Prepare the HSMs

    Follow steps 1 to 4 of [Use an HSM](use_an_hsm.md).

    ## 2. Switch each node

    On each node, one at a time:

    1. Drain the node.
    2. Add the `encryption` block of [Use an HSM](use_an_hsm.md), step 5, to `core.yaml`, with the current key file as the previous key:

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
          previous-key:
            file:
              path: encryption.key
        ```

    3. Restart Ella Core, as in [Use an HSM](use_an_hsm.md), step 6.
    4. Resume the node.

    ## 3. Verify

    Once every node runs with the HSM key, the leader logs the audit event `retire_cluster_key`.

    Until then, the leader logs `The cluster key change waits for members to use <key>`, with the nodes it waits for. A node that stays down blocks the change: [remove it](../reference/api/cluster.md#remove-a-cluster-member) from the cluster.

    ## 4. Remove the previous key

    On each node, one at a time:

    1. Drain the node.
    2. Remove `previous-key` from `core.yaml`.
    3. Restart Ella Core.
    4. Resume the node.
    5. Move `encryption.key` off the node.

    Keep the previous key file offline for as long as you keep backups taken before the change. Restoring them needs it.

=== "Kubernetes"

    On a standalone deployment, the pod is `ella-core-0`. In a cluster, node `<n>`'s pod is `ella-core-<n>-0`.

    To restart a node:

    1. Drain the node.
    2. Restart its pod:

        ```shell
        kubectl -n ella delete pod ella-core-<n>-0
        kubectl -n ella wait --for=condition=Ready pod/ella-core-<n>-0 --timeout=10m
        ```

    3. Resume the node.

    ## 1. Keep the current key as the previous key

    ```shell
    kubectl -n ella get secret ella-core-encryption -o jsonpath='{.data.key}' | base64 -d > encryption-previous.key
    kubectl -n ella create secret generic ella-core-encryption-previous --from-file=key=encryption-previous.key
    helm upgrade ella-core oci://ghcr.io/ellanetworks/charts/ella-core --version <current-version> --namespace ella --reuse-values \
      --set encryption.previousSecretName=ella-core-encryption-previous
    ```

    Restart each node, one at a time.

    ## 2. Replace the key

    ```shell
    kubectl -n ella create secret generic ella-core-encryption --from-literal=key="$(openssl rand -base64 32)" \
      --dry-run=client -o yaml | kubectl apply -f -
    ```

    Restart each node, one at a time.

    ## 3. Verify

    Once every node runs with the new key, the leader logs the audit event `retire_cluster_key`:

    ```shell
    kubectl -n ella logs -l app.kubernetes.io/name=ella-core --tail=-1 | grep retire_cluster_key
    ```

    Until then, the leader logs `The cluster key change waits for members to use <key>`, with the nodes it waits for. A node that stays down blocks the change: [remove it](../reference/api/cluster.md#remove-a-cluster-member) from the cluster.

    ## 4. Remove the previous key

    ```shell
    helm upgrade ella-core oci://ghcr.io/ellanetworks/charts/ella-core --version <current-version> --namespace ella --reuse-values \
      --set encryption.previousSecretName=
    ```

    Restart each node, one at a time.

    Delete the Secret:

    ```shell
    kubectl -n ella delete secret ella-core-encryption-previous
    ```

    Keep `encryption-previous.key` offline for as long as you keep backups taken before the change. Restoring them needs it.
