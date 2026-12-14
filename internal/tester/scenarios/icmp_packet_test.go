// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package scenarios

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"testing"

	"github.com/ellanetworks/core/internal/ndp"
)

func echoReplyFrom(request []byte) []byte {
	reply := bytes.Clone(request)
	copy(reply[12:16], request[16:20])
	copy(reply[16:20], request[12:16])
	reply[ipv4HeaderLen] = icmpEchoReply
	reply[ipv4HeaderLen+2], reply[ipv4HeaderLen+3] = 0, 0
	sum := checksum(0, reply[ipv4HeaderLen:])
	reply[ipv4HeaderLen+2], reply[ipv4HeaderLen+3] = byte(sum>>8), byte(sum)

	return reply
}

func TestICMPEchoRequestChecksums(t *testing.T) {
	pkt := ICMPEchoRequest(netip.MustParseAddr("10.45.0.2"), netip.MustParseAddr("10.6.0.3"), 7, 9, []byte("payload"))

	if got := checksum(0, pkt[:ipv4HeaderLen]); got != 0 {
		t.Fatalf("IPv4 header checksum does not verify: %#x", got)
	}

	if got := checksum(0, pkt[ipv4HeaderLen:]); got != 0 {
		t.Fatalf("ICMP checksum does not verify: %#x", got)
	}

	if pkt[ipv4HeaderLen] != icmpEchoRequest {
		t.Fatalf("ICMP type = %d, want echo request", pkt[ipv4HeaderLen])
	}
}

func TestParseICMPEchoReply(t *testing.T) {
	req := ICMPEchoRequest(netip.MustParseAddr("10.45.0.2"), netip.MustParseAddr("10.6.0.3"), 7, 9, []byte("payload"))

	id, seq, payload, ok := ParseICMPEchoReply(echoReplyFrom(req))
	if !ok || id != 7 || seq != 9 || string(payload) != "payload" {
		t.Fatalf("ParseICMPEchoReply = %d, %d, %q, %v", id, seq, payload, ok)
	}

	if _, _, _, ok := ParseICMPEchoReply(req); ok {
		t.Fatal("parsed an echo request as a reply")
	}

	if _, _, _, ok := ParseICMPEchoReply(req[:ipv4HeaderLen+4]); ok {
		t.Fatal("parsed a truncated packet")
	}

	if _, _, _, ok := ParseICMPEchoReply(UDPPacket(netip.MustParseAddrPort("10.6.0.3:9"), netip.MustParseAddrPort("10.45.0.2:9"), nil)); ok {
		t.Fatal("parsed a UDP packet as ICMP")
	}
}

func TestICMPv6EchoRequestRoundTrip(t *testing.T) {
	src, dst := netip.MustParseAddr("fd45::1"), netip.MustParseAddr("fd00:6::3")
	req := ICMPEchoRequest(src, dst, 7, 9, []byte("payload"))

	if req[0]>>4 != 6 || req[ipv6HeaderLen] != icmpv6EchoRequest {
		t.Fatalf("not an ICMPv6 echo request: % x", req[:ipv6HeaderLen+1])
	}

	if got := ndp.ICMPv6Checksum(src, dst, req[ipv6HeaderLen:]); got != 0 {
		t.Fatalf("ICMPv6 checksum does not verify: %#x", got)
	}

	reply := bytes.Clone(req)
	copy(reply[8:24], req[24:40])
	copy(reply[24:40], req[8:24])
	reply[ipv6HeaderLen] = icmpv6EchoReply

	id, seq, payload, ok := ParseICMPEchoReply(reply)
	if !ok || id != 7 || seq != 9 || string(payload) != "payload" {
		t.Fatalf("ParseICMPEchoReply = %d, %d, %q, %v", id, seq, payload, ok)
	}

	if _, _, _, ok := ParseICMPEchoReply(req); ok {
		t.Fatal("parsed an ICMPv6 echo request as a reply")
	}
}

func TestRouterSolicitationValidates(t *testing.T) {
	src := netip.MustParseAddr("fe80::1234:5678:9abc:def0")
	rs := RouterSolicitation(src)

	if rs[7] != ndpHopLimit {
		t.Fatalf("hop limit = %d, want %d", rs[7], ndpHopLimit)
	}

	if err := ndp.ValidateRouterSolicitation(src, allRoutersMulticast, rs[ipv6HeaderLen:]); err != nil {
		t.Fatalf("Router Solicitation does not validate: %v", err)
	}
}

func TestParseRouterAdvertisementPrefix(t *testing.T) {
	router, ue := netip.MustParseAddr("fe80::1"), netip.MustParseAddr("fe80::1234:5678:9abc:def0")
	prefix := netip.MustParsePrefix("fd45:0:0:7::/64")

	body, err := ndp.BuildRA(ndp.RAParams{SrcIP: router, DstIP: ue, Prefix: prefix, OnLink: true, Autonomous: true, MTU: 1400})
	if err != nil {
		t.Fatalf("build RA: %v", err)
	}

	got, ok := ParseRouterAdvertisementPrefix(ipv6Packet(router, ue, ndpHopLimit, body))
	if !ok || got != prefix {
		t.Fatalf("prefix = %v, %v, want %v", got, ok, prefix)
	}

	if a := AddressFromPrefix(got, ue); a != netip.MustParseAddr("fd45:0:0:7:1234:5678:9abc:def0") {
		t.Fatalf("address = %v", a)
	}

	if _, ok := ParseRouterAdvertisementPrefix(RouterSolicitation(ue)); ok {
		t.Fatal("parsed a Router Solicitation as an advertisement")
	}
}

func TestTCPSynChecksumsAndSynAckParse(t *testing.T) {
	for _, tc := range []struct{ client, server string }{
		{"10.45.0.2:40000", "10.6.0.3:34242"},
		{"[fd45::2]:40000", "[fd00:6::3]:34242"},
	} {
		client, server := netip.MustParseAddrPort(tc.client), netip.MustParseAddrPort(tc.server)
		syn := TCPSyn(client, server, 100)

		hdr := ipv4HeaderLen
		if client.Addr().Is6() {
			hdr = ipv6HeaderLen
		}

		tcp := syn[hdr:]
		if got := checksum(checksum(0, tcpPseudoHeader(client.Addr(), server.Addr(), len(tcp)))^0xffff, tcp); got != 0 {
			t.Fatalf("%s: TCP checksum does not verify: %#x", tc.client, got)
		}

		if _, _, _, ok := ParseTCPSynAck(syn); ok {
			t.Fatalf("%s: parsed a SYN as a SYN-ACK", tc.client)
		}

		synAck := TCPSyn(server, client, 7)
		synAck[hdr+13] |= tcpFlagACK
		binary.BigEndian.PutUint32(synAck[hdr+8:hdr+12], 101)

		src, dst, ack, ok := ParseTCPSynAck(synAck)
		if !ok || src != server || dst != client || ack != 101 {
			t.Fatalf("%s: ParseTCPSynAck = %v, %v, %d, %v", tc.client, src, dst, ack, ok)
		}
	}
}
