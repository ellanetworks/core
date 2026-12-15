// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package scenarios

import (
	"encoding/binary"
	"net/netip"
)

const (
	tcpHeaderLen = 20
	protoTCP     = 6
	tcpFlagSYN   = 0x02
	tcpFlagACK   = 0x10
	tcpWindow    = 65535
)

func TCPSyn(src, dst netip.AddrPort, seq uint32) []byte {
	tcp := make([]byte, tcpHeaderLen)
	binary.BigEndian.PutUint16(tcp[0:2], src.Port())
	binary.BigEndian.PutUint16(tcp[2:4], dst.Port())
	binary.BigEndian.PutUint32(tcp[4:8], seq)
	tcp[12] = tcpHeaderLen / 4 << 4
	tcp[13] = tcpFlagSYN
	binary.BigEndian.PutUint16(tcp[14:16], tcpWindow)
	binary.BigEndian.PutUint16(tcp[16:18], checksum(checksum(0, tcpPseudoHeader(src.Addr(), dst.Addr(), len(tcp)))^0xffff, tcp))

	if src.Addr().Is4() {
		ip := make([]byte, ipv4HeaderLen, ipv4HeaderLen+len(tcp))
		ip[0] = 0x45
		binary.BigEndian.PutUint16(ip[2:4], uint16(ipv4HeaderLen+len(tcp)))
		ip[8] = packetTTL
		ip[ipv4ProtocolByte] = protoTCP
		s, d := src.Addr().As4(), dst.Addr().As4()
		copy(ip[12:16], s[:])
		copy(ip[16:20], d[:])
		binary.BigEndian.PutUint16(ip[10:12], checksum(0, ip))

		return append(ip, tcp...)
	}

	ip := make([]byte, ipv6HeaderLen, ipv6HeaderLen+len(tcp))
	ip[0] = 0x60
	binary.BigEndian.PutUint16(ip[4:6], uint16(len(tcp)))
	ip[6] = protoTCP
	ip[7] = packetTTL
	s, d := src.Addr().As16(), dst.Addr().As16()
	copy(ip[8:24], s[:])
	copy(ip[24:40], d[:])

	return append(ip, tcp...)
}

func tcpPseudoHeader(src, dst netip.Addr, length int) []byte {
	if src.Is4() {
		s, d := src.As4(), dst.As4()
		pseudo := append(append(make([]byte, 0, 12), s[:]...), d[:]...)

		return binary.BigEndian.AppendUint16(append(pseudo, 0, protoTCP), uint16(length))
	}

	s, d := src.As16(), dst.As16()
	pseudo := append(append(make([]byte, 0, 40), s[:]...), d[:]...)
	pseudo = binary.BigEndian.AppendUint32(pseudo, uint32(length))

	return append(pseudo, 0, 0, 0, protoTCP)
}

func ParseTCPSynAck(packet []byte) (src, dst netip.AddrPort, ack uint32, ok bool) {
	var (
		tcp      []byte
		from, to netip.Addr
	)

	switch {
	case len(packet) >= ipv4HeaderLen && packet[0]>>4 == 4 && packet[ipv4ProtocolByte] == protoTCP:
		ihl := int(packet[0]&0x0f) * 4
		if ihl < ipv4HeaderLen || len(packet) < ihl+tcpHeaderLen {
			return src, dst, 0, false
		}

		from, to = netip.AddrFrom4([4]byte(packet[12:16])), netip.AddrFrom4([4]byte(packet[16:20]))
		tcp = packet[ihl:]
	case len(packet) >= ipv6HeaderLen+tcpHeaderLen && packet[0]>>4 == 6 && packet[6] == protoTCP:
		from, to = netip.AddrFrom16([16]byte(packet[8:24])), netip.AddrFrom16([16]byte(packet[24:40]))
		tcp = packet[ipv6HeaderLen:]
	default:
		return src, dst, 0, false
	}

	if tcp[13]&(tcpFlagSYN|tcpFlagACK) != tcpFlagSYN|tcpFlagACK {
		return src, dst, 0, false
	}

	src = netip.AddrPortFrom(from, binary.BigEndian.Uint16(tcp[0:2]))
	dst = netip.AddrPortFrom(to, binary.BigEndian.Uint16(tcp[2:4]))

	return src, dst, binary.BigEndian.Uint32(tcp[8:12]), true
}
