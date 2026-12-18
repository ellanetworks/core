---
description: Step-by-step instructions to give radios internet access through the Ella Core host.
---

# Give Radios Internet Access

Follow this guide to give radios connected to the Ella Core host internet access, for example when the radio is managed from the cloud.

## Pre-requisites

To follow this guide, you will need:

- A host with two network interfaces:
    - A RAN interface connected to the radios, used for N2 / N3
    - An uplink interface with internet access

The instructions below use the following values. Adapt them to your setup.

| Value                 | Example       |
| --------------------- | ------------- |
| RAN interface         | `ens4`        |
| RAN interface address | `10.3.0.2/24` |
| RAN subnet            | `10.3.0.0/24` |
| Uplink interface      | `ens3`        |

## 1. Assign addresses to the radios

Skip this step if your radios use static addresses with `10.3.0.2` as gateway and a DNS server.

Install dnsmasq:

```shell
sudo apt update
sudo apt install dnsmasq
```

Create `/etc/dnsmasq.d/ella-radios.conf`:

```ini
port=0
interface=ens4
bind-dynamic
dhcp-range=10.3.0.100,10.3.0.200,12h
dhcp-option=option:router,10.3.0.2
dhcp-option=option:dns-server,1.1.1.1
```

Restart dnsmasq:

```shell
sudo systemctl restart dnsmasq
```

## 2. Allow radio traffic through the host

Create `/etc/ella-radios.nft`:

```
table ip ella-radios-nat
delete table ip ella-radios-nat
table ip ella-radios-nat {
	chain postrouting {
		type nat hook postrouting priority srcnat; policy accept;
		ip saddr 10.3.0.0/24 oifname "ens3" masquerade
	}
}
add rule inet filter forward iifname "ens4" oifname "ens3" ip saddr 10.3.0.0/24 accept
add rule inet filter forward ct state established,related accept
```

Create `/etc/systemd/system/ella-radios.service`:

```ini
[Unit]
Description=Ella Core radio internet access
After=snap.ella-core.cored.service

[Service]
Type=oneshot
RemainAfterExit=true
TimeoutStartSec=120
ExecStartPre=/bin/sh -c 'until nft list chain inet filter forward >/dev/null 2>&1; do sleep 1; done'
ExecStart=/usr/sbin/nft -f /etc/ella-radios.nft

[Install]
WantedBy=multi-user.target
```

Enable and start the service:

```shell
sudo systemctl daemon-reload
sudo systemctl enable --now ella-radios.service
```

## 3. Configure the radio

1. Set the radio's WAN interface to DHCP, or to a static address in `10.3.0.0/24` with `10.3.0.2` as gateway and a DNS server.
2. Connect the radio to the RAN interface.
3. Set the MME / AMF address to `10.3.0.2`. Use port `36412` for 4G radios and port `38412` for 5G radios.

## 4. Validate

List the DHCP leases:

```shell
cat /var/lib/misc/dnsmasq.leases
```

Open Ella Core in your web browser and click on **Radios**. The radio is listed once it connects.
