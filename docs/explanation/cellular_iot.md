---
description: How Ella Core carries data for NB-IoT and LTE-M devices over the control plane.
---

# Cellular IoT

NB-IoT and LTE-M devices send a few small packets, then sleep for long periods. For them, setting up a radio bearer costs more signalling than the data it carries. 3GPP's control plane CIoT optimisation removes that cost: the device sends its IP packets inside NAS messages, over the signalling connection it already has.

## Choosing the control plane

The device says, when it registers, whether it supports control plane CIoT optimisation and whether it prefers it. Ella Core grants what the device asks for. It uses the control plane when the device prefers it, or when the device cannot send data any other way, which is the case for many NB-IoT devices. Every session the device then opens is control plane only, with no radio bearer.

4G and 5G work the same way. On 4G, the data travels in ESM DATA TRANSPORT messages. On 5G, it travels in UL and DL NAS TRANSPORT messages.

## One message for an idle device

An idle device that has a packet to send does not need to reconnect first. It puts the packet in its Control Plane Service Request, which Ella Core forwards as soon as it has checked the message's integrity. A device that only reports a reading sends one message and goes back to sleep.

The device can also tell Ella Core that it expects no reply, or a single reply. Ella Core then releases the connection right away, or after delivering that reply, instead of waiting for the radio's inactivity timer. The device spends less time awake, which is what makes its battery last years.

Downlink data for an idle device waits at the UPF while Ella Core pages the device, as for any other device.

## Same user plane

Control plane data enters and leaves the same eBPF datapath as data from a radio bearer. The UPF hands downlink packets to the control plane instead of tunnelling them to the radio, and uplink packets re-enter the datapath as if they came from the radio. Policies, NAT, routing, usage, and flow reports apply unchanged.

## Trade-offs

The control plane is meant for small, infrequent data. Each packet travels in a NAS message, so a device that sends a lot of data is better served by a radio bearer, which LTE-M devices can use. Control plane only sessions carry one QoS level: Ella Core does not add dedicated bearers or QoS flows to them.

Ella Core carries IP data only. It does not support non-IP data delivery, header compression, or user plane CIoT optimisation.
