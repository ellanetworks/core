// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package scenarios

import (
	"encoding/binary"
	"net/netip"

	"github.com/ellanetworks/core/internal/ndp"
)

const (
	protoICMP          = 1
	icmpHeaderLen      = 8
	icmpEchoReply      = 0
	icmpEchoRequest    = 8
	icmpv6EchoRequest  = 128
	icmpv6EchoReply    = 129
	ipv4ProtocolByte   = 9
	ndpHopLimit        = 255
	raHeaderLen        = 16
	prefixInfoLen      = 32
	prefixInfoPrefixAt = 16
)

var allRoutersMulticast = netip.MustParseAddr("ff02::2")

func ICMPEchoRequest(src, dst netip.Addr, id, seq uint16, payload []byte) []byte {
	if src.Is6() && !src.Is4In6() {
		return icmpv6EchoRequestPacket(src, dst, id, seq, payload)
	}

	icmp := make([]byte, icmpHeaderLen, icmpHeaderLen+len(payload))
	icmp[0] = icmpEchoRequest
	binary.BigEndian.PutUint16(icmp[4:6], id)
	binary.BigEndian.PutUint16(icmp[6:8], seq)
	icmp = append(icmp, payload...)
	binary.BigEndian.PutUint16(icmp[2:4], checksum(0, icmp))

	ip := make([]byte, ipv4HeaderLen, ipv4HeaderLen+len(icmp))
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:4], uint16(ipv4HeaderLen+len(icmp)))
	ip[8] = packetTTL
	ip[ipv4ProtocolByte] = protoICMP
	s, d := src.As4(), dst.As4()
	copy(ip[12:16], s[:])
	copy(ip[16:20], d[:])
	binary.BigEndian.PutUint16(ip[10:12], checksum(0, ip))

	return append(ip, icmp...)
}

func icmpv6EchoRequestPacket(src, dst netip.Addr, id, seq uint16, payload []byte) []byte {
	icmp := make([]byte, icmpHeaderLen, icmpHeaderLen+len(payload))
	icmp[0] = icmpv6EchoRequest
	binary.BigEndian.PutUint16(icmp[4:6], id)
	binary.BigEndian.PutUint16(icmp[6:8], seq)
	icmp = append(icmp, payload...)
	ndp.SetICMPv6Checksum(src, dst, icmp)

	return ipv6Packet(src, dst, packetTTL, icmp)
}

func ipv6Packet(src, dst netip.Addr, hopLimit uint8, icmp []byte) []byte {
	ip := make([]byte, ipv6HeaderLen, ipv6HeaderLen+len(icmp))
	ip[0] = 0x60
	binary.BigEndian.PutUint16(ip[4:6], uint16(len(icmp)))
	ip[6] = ndp.ICMPv6ProtocolNumber
	ip[7] = hopLimit
	s, d := src.As16(), dst.As16()
	copy(ip[8:24], s[:])
	copy(ip[24:40], d[:])

	return append(ip, icmp...)
}

func ParseICMPEchoReply(packet []byte) (id, seq uint16, payload []byte, ok bool) {
	if len(packet) > 0 && packet[0]>>4 == 6 {
		icmp, ok := icmpv6Body(packet)
		if !ok || len(icmp) < icmpHeaderLen || icmp[0] != icmpv6EchoReply || icmp[1] != 0 {
			return 0, 0, nil, false
		}

		return binary.BigEndian.Uint16(icmp[4:6]), binary.BigEndian.Uint16(icmp[6:8]), icmp[icmpHeaderLen:], true
	}

	if len(packet) < ipv4HeaderLen || packet[0]>>4 != 4 || packet[ipv4ProtocolByte] != protoICMP {
		return 0, 0, nil, false
	}

	ihl := int(packet[0]&0x0f) * 4

	total := int(binary.BigEndian.Uint16(packet[2:4]))
	if ihl < ipv4HeaderLen || total > len(packet) || total < ihl+icmpHeaderLen {
		return 0, 0, nil, false
	}

	icmp := packet[ihl:total]
	if icmp[0] != icmpEchoReply || icmp[1] != 0 {
		return 0, 0, nil, false
	}

	return binary.BigEndian.Uint16(icmp[4:6]), binary.BigEndian.Uint16(icmp[6:8]), icmp[icmpHeaderLen:], true
}

func icmpv6Body(packet []byte) ([]byte, bool) {
	if len(packet) < ipv6HeaderLen || packet[0]>>4 != 6 || packet[6] != ndp.ICMPv6ProtocolNumber {
		return nil, false
	}

	n := int(binary.BigEndian.Uint16(packet[4:6]))
	if ipv6HeaderLen+n > len(packet) {
		return nil, false
	}

	return packet[ipv6HeaderLen : ipv6HeaderLen+n], true
}

func RouterSolicitation(src netip.Addr) []byte {
	rs := make([]byte, icmpHeaderLen)
	rs[0] = ndp.ICMPv6TypeRouterSolicitation
	ndp.SetICMPv6Checksum(src, allRoutersMulticast, rs)

	return ipv6Packet(src, allRoutersMulticast, ndpHopLimit, rs)
}

func ParseRouterAdvertisementPrefix(packet []byte) (netip.Prefix, bool) {
	ra, ok := icmpv6Body(packet)
	if !ok || len(ra) < raHeaderLen || ra[0] != ndp.ICMPv6TypeRouterAdvertisement {
		return netip.Prefix{}, false
	}

	for opts := ra[raHeaderLen:]; len(opts) >= 2; {
		n := int(opts[1]) * 8
		if n == 0 || n > len(opts) {
			return netip.Prefix{}, false
		}

		if opts[0] == ndp.NDPOptionPrefixInformation && n >= prefixInfoLen {
			addr := netip.AddrFrom16([16]byte(opts[prefixInfoPrefixAt:prefixInfoLen]))

			p, err := addr.Prefix(int(opts[2]))
			if err == nil {
				return p, true
			}
		}

		opts = opts[n:]
	}

	return netip.Prefix{}, false
}

func AddressFromPrefix(prefix netip.Prefix, linkLocal netip.Addr) netip.Addr {
	p, ll := prefix.Addr().As16(), linkLocal.As16()
	copy(p[8:], ll[8:])

	return netip.AddrFrom16(p)
}
