// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package scenarios

import (
	"bytes"
	"fmt"
	"net/netip"
	"time"
)

type DataLink interface {
	SendData(packet []byte) error
	ReceiveData(timeout time.Duration) ([]byte, error)
}

func AwaitEchoReply(link DataLink, id, seq uint16, payload []byte, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("no echo reply %d/%d within %s", id, seq, timeout)
		}

		packet, err := link.ReceiveData(remaining)
		if err != nil {
			return fmt.Errorf("await echo reply %d/%d: %w", id, seq, err)
		}

		gotID, gotSeq, gotPayload, ok := ParseICMPEchoReply(packet)
		if ok && gotID == id && gotSeq == seq && bytes.Equal(gotPayload, payload) {
			return nil
		}
	}
}

func PingOverLink(link DataLink, src, dst netip.Addr, id, seq uint16, timeout time.Duration) error {
	payload := EchoPayload(id, seq)

	if err := link.SendData(ICMPEchoRequest(src, dst, id, seq, payload)); err != nil {
		return fmt.Errorf("send echo request to %s: %w", dst, err)
	}

	return AwaitEchoReply(link, id, seq, payload, timeout)
}

func AutoconfigureIPv6(link DataLink, linkLocal netip.Addr, timeout time.Duration) (netip.Addr, error) {
	if err := link.SendData(RouterSolicitation(linkLocal)); err != nil {
		return netip.Addr{}, fmt.Errorf("send Router Solicitation: %w", err)
	}

	deadline := time.Now().Add(timeout)

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return netip.Addr{}, fmt.Errorf("no Router Advertisement within %s", timeout)
		}

		packet, err := link.ReceiveData(remaining)
		if err != nil {
			return netip.Addr{}, fmt.Errorf("await Router Advertisement: %w", err)
		}

		if prefix, ok := ParseRouterAdvertisementPrefix(packet); ok {
			return AddressFromPrefix(prefix, linkLocal), nil
		}
	}
}

type UEAddresses struct {
	IPv4 netip.Addr
	IPv6 netip.Addr
}

func ResolveUEAddresses(link DataLink, ipv4, ipv6LinkLocal string, timeout time.Duration) (UEAddresses, error) {
	var out UEAddresses

	if ipv4 != "" {
		a, err := netip.ParseAddr(ipv4)
		if err != nil {
			return out, fmt.Errorf("parse UE IPv4 %q: %w", ipv4, err)
		}

		out.IPv4 = a
	}

	if ipv6LinkLocal != "" {
		ll, err := netip.ParseAddr(ipv6LinkLocal)
		if err != nil {
			return out, fmt.Errorf("parse UE IPv6 link-local %q: %w", ipv6LinkLocal, err)
		}

		if out.IPv6, err = AutoconfigureIPv6(link, ll, timeout); err != nil {
			return out, err
		}
	}

	if !out.IPv4.IsValid() && !out.IPv6.IsValid() {
		return out, fmt.Errorf("the UE was assigned no address")
	}

	return out, nil
}

func (a UEAddresses) Pairs() [][2]netip.Addr {
	var out [][2]netip.Addr

	if a.IPv4.IsValid() {
		out = append(out, [2]netip.Addr{a.IPv4, netip.MustParseAddr(DefaultPingDestination)})
	}

	if a.IPv6.IsValid() {
		out = append(out, [2]netip.Addr{a.IPv6, netip.MustParseAddr(DefaultPingDestinationV6)})
	}

	return out
}

func (a UEAddresses) Primary() (src, dst netip.Addr) {
	p := a.Pairs()[0]

	return p[0], p[1]
}

func PingEachFamily(link DataLink, a UEAddresses, id uint16, timeout time.Duration) error {
	for i, p := range a.Pairs() {
		if err := PingOverLink(link, p[0], p[1], id, uint16(i+1), timeout); err != nil {
			return err
		}
	}

	return nil
}

func EchoPayload(id, seq uint16) []byte {
	return []byte(fmt.Sprintf("ella-cp-ciot-%d-%d", id, seq))
}

func AwaitSynAck(link DataLink, client, server netip.AddrPort, seq uint32, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("no SYN-ACK from %s within %s", server, timeout)
		}

		packet, err := link.ReceiveData(remaining)
		if err != nil {
			return fmt.Errorf("await SYN-ACK from %s: %w", server, err)
		}

		src, dst, ack, ok := ParseTCPSynAck(packet)
		if ok && src == server && dst == client && ack == seq+1 {
			return nil
		}
	}
}

func (a UEAddresses) PrimaryTCP(clientPort uint16) (client, server netip.AddrPort) {
	src, dst := a.Primary()

	return netip.AddrPortFrom(src, clientPort), netip.AddrPortFrom(dst, DefaultProbePort)
}
