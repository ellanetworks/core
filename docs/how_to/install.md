---
description: Step-by-step instructions to install Ella Core.
---

# Install

Ensure your system meets the [requirements](../reference/system_reqs.md). Then, choose one of the installation methods below.

=== "Snap (Recommended)"

    Install the Ella Core snap:

    ```bash
    sudo snap install ella-core
    ```

    Configure Ella Core:

    ```bash
    sudo vim /var/snap/ella-core/common/core.yaml
    ```

    Start Ella Core:

    ```bash
    sudo snap start --enable ella-core.cored
    ```

=== "Binary"

    Download and extract Ella Core (replace `amd64` with `arm64` on arm64 hosts):

    ```bash
    curl -L https://github.com/ellanetworks/core/releases/download/v1.23.0/ella-core-v1.23.0-linux-amd64.tar.gz | tar xz
    cd ella-core-v1.23.0-linux-amd64
    ```

    Configure Ella Core:

    ```bash
    vim core.yaml
    ```

    Start Ella Core:

    ```bash
    sudo ./core --config core.yaml
    ```

=== "Source"

    Install the required dependencies:

    ```shell
    sudo snap install go --channel=1.27/stable --classic
    sudo snap install node --channel=24/stable --classic
    sudo apt update
    sudo apt -y install gcc
    ```

    Clone the Ella Core repository:

    ```shell
    git clone https://github.com/ellanetworks/core.git
    cd core
    ```

    Build the frontend:

    ```shell
    npm install --prefix ui
    npm run build --prefix ui
    ```

    Build Ella Core:

    ```shell
    REVISION=`git rev-parse HEAD`
    go build -ldflags "-X github.com/ellanetworks/core/version.GitCommit=${REVISION}" ./cmd/core/main.go
    ```

    Configure Ella Core:

    ```bash
    vim core.yaml
    ```

    Start Ella Core:

    ```bash
    sudo ./main -config core.yaml
    ```

=== "Docker"

    Create a new directory:

    ```shell
    mkdir ella
    cd ella
    ```

    Copy the following file into this directory:

    ```yaml title="docker-compose.yaml"
    configs:
      ella_config:
        content: |
          logging:
            system:
              level: "info"
              output: "stdout"
            audit:
              output: "stdout"
          db:
            path: "/data/ella.db"
          interfaces:
            n2:
              address: "10.3.0.2"
              ngap-port: 38412
            n3:
              name: "n3"
            n6:
              name: "eth0"
            api:
              address: "0.0.0.0"
              port: 5002
          datapath:
            attach-mode: "tcx"

    services:
      ella-core:
        image: ghcr.io/ellanetworks/ella-core:v1.23.0
        configs:
          - source: ella_config
            target: /core.yaml
        restart: unless-stopped
        entrypoint: /bin/core --config /core.yaml
        privileged: true
        volumes:
          - ella-data:/data
        ports:
          - "5002:5002"
        networks:
          default:
            driver_opts:
              com.docker.network.endpoint.ifname: eth0
          n3:
            driver_opts:
              com.docker.network.endpoint.ifname: n3
            ipv4_address: 10.3.0.2

    networks:
      n3:
        internal: true
        ipam:
          config:
            - subnet: 10.3.0.0/24

    volumes:
      ella-data:
    ```

    Edit the file to match your network interfaces and desired configuration.

    !!! note
        This example uses `tcx` mode. To use `xdp-native`, run the container with `network_mode: host` and set `n3` and `n6` to host NICs with native XDP support.

    Start the Ella Core container:

    ```shell
    docker compose up -d
    ```

=== "Kubernetes"

    Ensure your Kubernetes cluster meets the [Kubernetes requirements](../reference/system_reqs.md#kubernetes).

    Create the namespace:

    ```bash
    kubectl create namespace ella
    kubectl label namespace ella pod-security.kubernetes.io/enforce=privileged pod-security.kubernetes.io/warn=privileged
    ```

    Create the encryption key, and keep a copy of it, apart from the backups:

    ```bash
    kubectl -n ella create secret generic ella-core-encryption --from-literal=key="$(openssl rand -base64 32)"
    ```

    Create `values.yaml`. Set `master` to the host interface that connects to your radios, and `ranAddress` to the N2/N3 address:

    ```yaml
    nodes:
      - ranAddress: 192.168.252.3/24
    ran:
      networkAttachment:
        master: eth1
    ```

    Deploy Ella Core:

    ```bash
    helm install ella-core oci://ghcr.io/ellanetworks/charts/ella-core --version v1.23.0 --namespace ella -f values.yaml
    ```

    Open the API:

    ```bash
    kubectl -n ella port-forward service/ella-core 5002:5002
    ```

    The API address is `http://localhost:5002`. See the [chart reference](https://github.com/ellanetworks/core/tree/main/charts/ella-core) for all values.

    !!! note
        The chart uses `tcx` mode. To use `xdp-native`, move physical N3 and N6 NICs with native XDP support into the pod (e.g. with `host-device`) instead of using macvlan and `eth0`, and put both in a VRF.
