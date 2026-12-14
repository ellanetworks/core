---
description: How Ella Core serves IoT devices.
---

# IoT

Ella Core can serve IoT devices on 4G and 5G. It supports RedCap, LTE-M (Cat-M), and NB-IoT devices.

## LTE-M (Cat-M)

Ella Core serves LTE-M devices on 4G, and on 5G through an ng-eNB. It reports them as LTE-M to the home network, and supports their enhanced coverage modes.

## RedCap

Ella Core serves RedCap devices like other 5G devices. It identifies them from the radio's indication and reports them as RedCap to the home network, so a home network can restrict RedCap separately from NR.

## NB-IoT

Ella Core serves NB-IoT devices on 4G, and on 5G through an ng-eNB. It keeps them in NB-IoT tracking areas and pages them as NB-IoT devices.

## Battery life

Ella Core grants LTE-M and NB-IoT devices the power saving mode and extended DRX values they request, so they can sleep between transmissions. It does not page a device in power saving mode.

## Control plane CIoT optimisation

Ella Core lets devices send IP data inside NAS messages instead of over a radio bearer. NB-IoT devices rely on it. LTE-M devices can use it too. An idle device can send a packet and return to sleep with a single message. Ella Core carries IP data only.

See [3GPP Compliance](../reference/3gpp_compliance.md) for the supported procedures.
