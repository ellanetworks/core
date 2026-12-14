// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package ebpf

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/cilium/ebpf/ringbuf"
)

const ohcToCP = 0x01 | 0x20

func cpDeliveryPDR(seid uint64) PdrInfo {
	return PdrInfo{
		IMSI: "001010000000001",
		SEID: seid,
		Far:  FarInfo{Action: 0x02, OuterHeaderCreation: ohcToCP},
		Qer:  QerInfo{Qfi: 5},
	}
}

func TestCPDeliveryCapturesDownlinkForTheControlPlane(t *testing.T) {
	requireProgTestRun(t)

	cases := []struct {
		name   string
		key    netip.Addr
		ue     netip.Addr
		packet func(netip.Addr) []byte
		family byte
		ether  uint16
	}{
		{
			name: "IPv4",
			key:  netip.AddrFrom4([4]byte{10, 45, 0, 9}),
			ue:   netip.AddrFrom4([4]byte{10, 45, 0, 9}),
			packet: func(ue netip.Addr) []byte {
				return ipv4Packet([4]byte{8, 8, 8, 8}, ue.As4(), 17, udpDatagram(4000, 4001, []byte("cp data")))
			},
			family: 4,
			ether:  0x0800,
		},
		{
			name: "IPv6",
			key:  netip.MustParseAddr("2001:db8:2::"),
			ue:   netip.MustParseAddr("2001:db8:2::9"),
			packet: func(ue netip.Addr) []byte {
				return ipv6Packet(netip.MustParseAddr("2001:db8:ffff::1").As16(), ue.As16(), 17, udpDatagram(4000, 4001, []byte("cp data")))
			},
			family: 6,
			ether:  0x86DD,
		},
	}

	for _, tc := range cases {
		for _, padding := range []int{0, 24} {
			t.Run(fmt.Sprintf("%s/padding=%d", tc.name, padding), func(t *testing.T) {
				deliverToControlPlane(t, tc.key, tc.packet(tc.ue), padding, tc.ether, tc.family)
			})
		}
	}
}

func deliverToControlPlane(t *testing.T, key netip.Addr, inner []byte, padding int, ether uint16, family byte) {
	t.Helper()

	obj := loadProgram(t, 1, 0)

	const seid = uint64(0xC10D)

	if err := obj.PutPdrDownlink(key, cpDeliveryPDR(seid)); err != nil {
		t.Fatalf("install CP delivery PDR: %v", err)
	}

	reader, err := ringbuf.NewReader(obj.CpDeliveryMap)
	if err != nil {
		t.Fatalf("open cp_delivery_map reader: %v", err)
	}

	defer func() { _ = reader.Close() }()

	frame := append(ethFrame(ether, inner), make([]byte, padding)...)

	if action := runXDP(t, obj.UpfEntryFunc, frame); action != ActionDrop {
		t.Fatalf("XDP action = %d, want ActionDrop (%d): the packet leaves through the control plane", action, ActionDrop)
	}

	sample := readRingRecord(t, reader)
	if sample == nil {
		t.Fatal("no record in cp_delivery_map")
	}

	if len(sample) < 16 {
		t.Fatalf("record too short: %d bytes", len(sample))
	}

	if got := binary.NativeEndian.Uint64(sample[0:8]); got != seid {
		t.Errorf("record SEID = %#x, want %#x", got, seid)
	}

	if got := sample[13]; got != family {
		t.Errorf("record family = %d, want %d", got, family)
	}

	if !bytes.Equal(sample[16:], inner) {
		t.Errorf("delivered payload is %d bytes, want the %d-byte downlink L3 packet", len(sample)-16, len(inner))
	}
}

func TestCPDeliveryIgnoresTheN3MTU(t *testing.T) {
	requireProgTestRun(t)

	const seid = uint64(0xC10E)

	f := setupT2(t, false)
	if err := f.obj.PutPdrDownlink(netip.AddrFrom4(ueIP), cpDeliveryPDR(seid)); err != nil {
		t.Fatalf("install CP delivery PDR: %v", err)
	}

	shrinkN3MTU(t)

	reader, err := ringbuf.NewReader(f.obj.CpDeliveryMap)
	if err != nil {
		t.Fatalf("open cp_delivery_map reader: %v", err)
	}

	defer func() { _ = reader.Close() }()

	capFD := f.captureN6(t)

	big := withDF(ipv4Packet(serverIP, ueIP, 17, udpDatagram(4000, 4001, bytesOf(1400))))
	f.injectDownlink(t, ethFrame(0x0800, big))

	sample := readRingRecord(t, reader)
	if sample == nil || !bytes.Equal(sample[16:], big) {
		t.Fatal("a packet larger than the N3 MTU was not delivered to the control plane")
	}

	if got := captureMatching(capFD, 200*time.Millisecond, func(fr []byte) bool {
		return isInnerIPv4(fr, 1, serverIP)
	}); got != nil {
		t.Fatal("the UPF answered a control plane delivery with an ICMP fragmentation-needed")
	}
}
