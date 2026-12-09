// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package ebpf

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net/netip"
	"os"
	"testing"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/rlimit"
)

var (
	canonicalUEv4       = netip.AddrFrom4([4]byte{10, 0, 0, 9})
	canonicalUEv6Prefix = netip.MustParseAddr("2001:db8::")
)

func TestParseGTPTruncatedExtension(t *testing.T) {
	requireProgTestRun(t)

	const validTEID = 0x11223344

	obj := loadUplinkTestObjects(t, validTEID)

	tests := []struct {
		name string
		teid uint32
	}{
		{name: "valid TEID, truncated extension", teid: validTEID},
		{name: "unknown TEID, truncated extension", teid: 0xDEADBEEF},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			action := runXDP(t, obj.UpfEntryFunc, malformedUplinkGTPv4(tc.teid))

			if action != ActionPass {
				t.Fatalf("teid=%#x: malformed GTP-U packet got XDP action %d, want ActionPass (%d)", tc.teid, action, ActionPass)
			}
		})
	}
}

// RFC 1858
func TestOuterFragmentNotParsedAsGTPU(t *testing.T) {
	requireProgTestRun(t)

	const teid = 0x11223344

	obj := loadUplinkTestObjects(t, teid)

	gtp := make([]byte, 8)
	gtp[0] = 0x30
	gtp[1] = 0xFF
	binary.BigEndian.PutUint32(gtp[4:8], teid)

	payload := append(udpDatagram(3000, GTPUDPPort, gtp), innerIPv4UDP([4]byte{8, 8, 8, 8}, 53)...)

	ip4 := ipv4Packet(testGNBIP, testUPFN3IP, 17, payload)
	binary.BigEndian.PutUint16(ip4[6:8], 1)

	action := runXDP(t, obj.UpfEntryFunc, ethFrame(0x0800, ip4))

	if action != ActionPass {
		t.Errorf("later fragment on N3 got XDP action %d, want ActionPass (%d): its payload was read as a GTP-U header", action, ActionPass)
	}
}

func TestEntrypointClassifiesByPacketType(t *testing.T) {
	requireProgTestRun(t)

	obj := loadProgram(t, 2, 3)

	action := runXDP(t, obj.UpfEntryFunc, ethFrame(0x0800, innerIPv4UDP([4]byte{8, 8, 8, 8}, 53)))

	if action != ActionPass {
		t.Fatalf("plain downlink packet with no session got XDP action %d, want ActionPass (%d)", action, ActionPass)
	}
}

func requireProgTestRun(t *testing.T) {
	t.Helper()

	if os.Geteuid() != 0 {
		const msg = "BPF_PROG_TEST_RUN requires root/CAP_BPF"
		if os.Getenv("EBPF_REQUIRE_PRIVILEGED") != "" {
			t.Fatal(msg)
		}

		t.Skip(msg + "; skipping")
	}

	if err := rlimit.RemoveMemlock(); err != nil {
		t.Fatalf("cannot remove memlock rlimit: %v", err)
	}
}

func loadProgram(t *testing.T, n3Ifindex, n6Ifindex int) *BpfObjects {
	t.Helper()

	return loadProgramConfig(t, false, false, n3Ifindex, n6Ifindex, 0, 0)
}

func loadProgramVLAN(t *testing.T, n3Ifindex, n6Ifindex int, n3Vlan, n6Vlan uint32) *BpfObjects {
	t.Helper()

	return loadProgramConfig(t, false, false, n3Ifindex, n6Ifindex, n3Vlan, n6Vlan)
}

func loadProgramFlow(t *testing.T, n3Ifindex, n6Ifindex int) *BpfObjects {
	t.Helper()

	return loadProgramConfig(t, true, false, n3Ifindex, n6Ifindex, 0, 0)
}

func testAttachModeTCX() bool { return os.Getenv("ELLA_TEST_ATTACH_MODE") == "tcx" }

func loadAttachedProgramConfig(t *testing.T, flowAccounting, masquerade bool, n3Ifindex, n6Ifindex int, n3Vlan, n6Vlan uint32) *BpfObjects {
	t.Helper()

	obj := NewBpfObjects(flowAccounting, masquerade, n3Ifindex, n6Ifindex, n3Vlan, n6Vlan)
	obj.UseTCX = testAttachModeTCX()

	if err := obj.Load(); err != nil {
		var ve *ebpf.VerifierError
		if errors.As(err, &ve) {
			t.Fatalf("load N3/N6 objects: verifier error: %+v", ve)
		}

		t.Fatalf("load N3/N6 objects: %v", err)
	}

	t.Cleanup(func() { _ = obj.Close() })

	return obj
}

func loadProgramConfig(t *testing.T, flowAccounting, masquerade bool, n3Ifindex, n6Ifindex int, n3Vlan, n6Vlan uint32) *BpfObjects {
	t.Helper()

	if testAttachModeTCX() {
		t.Skip("unattached XDP program: identical to the XDP fixture run")
	}

	obj := NewBpfObjects(flowAccounting, masquerade, n3Ifindex, n6Ifindex, n3Vlan, n6Vlan)
	if err := obj.Load(); err != nil {
		var ve *ebpf.VerifierError
		if errors.As(err, &ve) {
			t.Fatalf("load N3/N6 objects: verifier error: %+v", ve)
		}

		t.Fatalf("load N3/N6 objects: %v", err)
	}

	t.Cleanup(func() { _ = obj.Close() })

	return obj
}

func loadN3N6Program(t *testing.T) *BpfObjects {
	t.Helper()

	return loadProgram(t, 0, 1)
}

func putForwardingUplinkPDR(t *testing.T, obj *BpfObjects, teid, filterIndex uint32) {
	t.Helper()

	putForwardingUplinkPDRUE(t, obj, teid, filterIndex, canonicalUEv4, canonicalUEv6Prefix)
}

func putForwardingUplinkPDRUE(t *testing.T, obj *BpfObjects, teid, filterIndex uint32, ueV4, ueV6 netip.Addr) {
	t.Helper()

	pdr := PdrInfo{
		OuterHeaderRemoval: 0,
		IMSI:               "001010000000001",
		Far:                FarInfo{Action: 0x02},
		Qer:                QerInfo{GateStatusUL: 0, MaxBitrateUL: 0},
		FilterMapIndex:     filterIndex,
		UEIPv4:             ueV4,
		UEIPv6Prefix:       ueV6,
	}
	if err := obj.PutPdrUplink(teid, pdr); err != nil {
		t.Fatalf("install uplink PDR: %v", err)
	}
}

func loadUplinkTestObjects(t *testing.T, teid uint32) *BpfObjects {
	t.Helper()

	obj := loadN3N6Program(t)
	putForwardingUplinkPDR(t, obj, teid, 0)

	return obj
}

func runXDP(t *testing.T, prog *ebpf.Program, packet []byte) uint32 {
	t.Helper()

	action, _ := runXDPOut(t, prog, packet)

	return action
}

func runXDPOut(t *testing.T, prog *ebpf.Program, packet []byte) (uint32, []byte) {
	t.Helper()

	opts := &ebpf.RunOptions{
		Data:    packet,
		DataOut: make([]byte, len(packet)+256),
	}

	action, err := prog.Run(opts)
	if err != nil {
		if errors.Is(err, ebpf.ErrNotSupported) {
			t.Skipf("BPF_PROG_TEST_RUN for XDP not supported on this kernel: %v", err)
		}

		t.Fatalf("run XDP program: %v", err)
	}

	return action, opts.DataOut
}

func TestGTPDecapsulation(t *testing.T) {
	requireProgTestRun(t)

	const teid = 0x21222324

	obj := loadN3N6Program(t)
	putForwardingUplinkPDR(t, obj, teid, 0)

	inner := innerIPv4UDP([4]byte{8, 8, 8, 8}, 53)

	action, out := runXDPOut(t, obj.UpfEntryFunc, uplinkGPDU(teid, inner))

	if action == ActionDrop || action == ActionAborted {
		t.Fatalf("decapsulated packet got XDP action %d, want a forwarding action", action)
	}

	if len(out) != ethHdrLen+len(inner) {
		t.Fatalf("decapsulated frame length = %d, want %d", len(out), ethHdrLen+len(inner))
	}

	if proto := binary.BigEndian.Uint16(out[12:14]); proto != 0x0800 {
		t.Fatalf("ethertype = %#04x, want 0x0800 (IPv4)", proto)
	}

	if !bytes.Equal(out[ethHdrLen:], inner) {
		t.Fatalf("inner packet altered by decapsulation:\n got %x\nwant %x", out[ethHdrLen:], inner)
	}
}

func TestGTPDecapsulationStackedExtHeaders(t *testing.T) {
	requireProgTestRun(t)

	const teid = 0x21222326

	obj := loadN3N6Program(t)
	putForwardingUplinkPDR(t, obj, teid, 0)

	inner := innerIPv4UDP([4]byte{8, 8, 8, 8}, 53)

	action, out := runXDPOut(t, obj.UpfEntryFunc,
		gtpHeaderTwoExtHeaders(teid, inner))

	if action == ActionDrop || action == ActionAborted {
		t.Fatalf("decapsulated packet got XDP action %d, want a forwarding action", action)
	}

	if len(out) != ethHdrLen+len(inner) {
		t.Fatalf("decapsulated frame length = %d, want %d", len(out), ethHdrLen+len(inner))
	}

	if !bytes.Equal(out[ethHdrLen:], inner) {
		t.Fatalf("inner packet altered by decapsulation:\n got %x\nwant %x", out[ethHdrLen:], inner)
	}
}

// TS 29.281 §7.3.1
func TestGTPErrorIndicationOnUnknownTEID(t *testing.T) {
	requireProgTestRun(t)

	obj := loadN3N6Program(t)

	const teid = 0x21222399

	in := uplinkGPDU(teid, innerIPv4UDP([4]byte{8, 8, 8, 8}, 53))

	action, out := runXDPOut(t, obj.UpfEntryFunc, in)

	if action != ActionTx {
		t.Fatalf("unknown-TEID G-PDU got XDP action %d, want ActionTx (%d) — the UPF must return a GTP-U Error Indication (TS 29.281 §7.3.1)", action, ActionTx)
	}

	const gtpErrorIndication = 26

	gtpOff := ethHdrLen + 20 + 8

	if got := out[gtpOff+1]; got != gtpErrorIndication {
		t.Errorf("GTP message type = %d, want %d (Error Indication)", got, gtpErrorIndication)
	}

	if hdrTeid := binary.BigEndian.Uint32(out[gtpOff+4 : gtpOff+8]); hdrTeid != 0 {
		t.Errorf("Error Indication header TEID = %#x, want 0 (TS 29.281 §5.1)", hdrTeid)
	}

	ieOff := gtpOff + 12
	if out[ieOff] != 16 {
		t.Errorf("first IE type = %d, want 16 (TEID Data I)", out[ieOff])
	}

	if ieTeid := binary.BigEndian.Uint32(out[ieOff+1 : ieOff+5]); ieTeid != teid {
		t.Errorf("TEID Data I = %#x, want %#x (the triggering TEID)", ieTeid, teid)
	}

	if out[ieOff+5] != 133 {
		t.Errorf("second IE type = %d, want 133 (GTP-U Peer Address)", out[ieOff+5])
	}

	if !bytes.Equal(out[ieOff+8:ieOff+12], testUPFN3IP[:]) {
		t.Errorf("GTP-U Peer Address = %v, want %v (the UPF)", out[ieOff+8:ieOff+12], testUPFN3IP)
	}

	if !bytes.Equal(out[ethHdrLen+12:ethHdrLen+16], testUPFN3IP[:]) {
		t.Errorf("outer src = %v, want %v (UPF)", out[ethHdrLen+12:ethHdrLen+16], testUPFN3IP)
	}

	if !bytes.Equal(out[ethHdrLen+16:ethHdrLen+20], testGNBIP[:]) {
		t.Errorf("outer dst = %v, want %v (reflected to the sender)", out[ethHdrLen+16:ethHdrLen+20], testGNBIP)
	}

	if wantLen := ethHdrLen + 20 + 8 + 24; len(out) != wantLen {
		t.Errorf("Error Indication frame length = %d, want %d (header + two IEs, T-PDU trimmed)", len(out), wantLen)
	}
}

// TS 29.281 §7.3.1
func TestGTPErrorIndicationOnUnknownTEIDIPv6Transport(t *testing.T) {
	requireProgTestRun(t)

	obj := loadN3N6Program(t)

	const teid = 0x21222398

	in := uplinkGPDUv6(teid, innerIPv4UDP([4]byte{8, 8, 8, 8}, 53))

	action, out := runXDPOut(t, obj.UpfEntryFunc, in)

	if action != ActionTx {
		t.Fatalf("unknown-TEID G-PDU over IPv6 transport got XDP action %d, want ActionTx (%d) — the UPF must return a GTP-U Error Indication (TS 29.281 §7.3.1)", action, ActionTx)
	}

	const gtpErrorIndication = 26

	gtpOff := ethHdrLen + 40 + 8

	if got := out[gtpOff+1]; got != gtpErrorIndication {
		t.Errorf("GTP message type = %d, want %d (Error Indication)", got, gtpErrorIndication)
	}

	if hdrTeid := binary.BigEndian.Uint32(out[gtpOff+4 : gtpOff+8]); hdrTeid != 0 {
		t.Errorf("Error Indication header TEID = %#x, want 0 (TS 29.281 §5.1)", hdrTeid)
	}

	ieOff := gtpOff + 12
	if out[ieOff] != 16 {
		t.Errorf("first IE type = %d, want 16 (TEID Data I)", out[ieOff])
	}

	if ieTeid := binary.BigEndian.Uint32(out[ieOff+1 : ieOff+5]); ieTeid != teid {
		t.Errorf("TEID Data I = %#x, want %#x (the triggering TEID)", ieTeid, teid)
	}

	if out[ieOff+5] != 133 {
		t.Errorf("second IE type = %d, want 133 (GTP-U Peer Address)", out[ieOff+5])
	}

	if ieLen := binary.BigEndian.Uint16(out[ieOff+6 : ieOff+8]); ieLen != 16 {
		t.Errorf("GTP-U Peer Address length = %d, want 16 (IPv6)", ieLen)
	}

	if !bytes.Equal(out[ieOff+8:ieOff+24], testUPFN3v6[:]) {
		t.Errorf("GTP-U Peer Address = %v, want %v (the UPF)", out[ieOff+8:ieOff+24], testUPFN3v6)
	}

	if !bytes.Equal(out[ethHdrLen+8:ethHdrLen+24], testUPFN3v6[:]) {
		t.Errorf("outer src = %v, want %v (UPF)", out[ethHdrLen+8:ethHdrLen+24], testUPFN3v6)
	}

	if !bytes.Equal(out[ethHdrLen+24:ethHdrLen+40], testGNBv6[:]) {
		t.Errorf("outer dst = %v, want %v (reflected to the sender)", out[ethHdrLen+24:ethHdrLen+40], testGNBv6)
	}

	if wantLen := ethHdrLen + 40 + 8 + 36; len(out) != wantLen {
		t.Errorf("Error Indication frame length = %d, want %d (header + two IEs, T-PDU trimmed)", len(out), wantLen)
	}
}

func TestGTPDecapsulationInnerIPv6(t *testing.T) {
	requireProgTestRun(t)

	const teid = 0x21222325

	obj := loadN3N6Program(t)
	putForwardingUplinkPDR(t, obj, teid, 0)

	inner := innerIPv6UDP(testUEv6, 53)

	action, out := runXDPOut(t, obj.UpfEntryFunc, uplinkGPDU(teid, inner))

	if action == ActionDrop || action == ActionAborted {
		t.Fatalf("decapsulated packet got XDP action %d, want a forwarding action", action)
	}

	if len(out) != ethHdrLen+len(inner) {
		t.Fatalf("decapsulated frame length = %d, want %d", len(out), ethHdrLen+len(inner))
	}

	if proto := binary.BigEndian.Uint16(out[12:14]); proto != 0x86DD {
		t.Fatalf("ethertype = %#04x, want 0x86dd (IPv6)", proto)
	}

	if !bytes.Equal(out[ethHdrLen:], inner) {
		t.Fatalf("inner packet altered by decapsulation:\n got %x\nwant %x", out[ethHdrLen:], inner)
	}
}

func TestGTPDecapsulationIPv6Transport(t *testing.T) {
	requireProgTestRun(t)

	const teid = 0x41424344

	obj := loadN3N6Program(t)
	putForwardingUplinkPDRv6Outer(t, obj, teid)

	inner := innerIPv4UDP([4]byte{8, 8, 8, 8}, 53)

	action, out := runXDPOut(t, obj.UpfEntryFunc, uplinkGPDUv6(teid, inner))

	if action == ActionDrop || action == ActionAborted {
		t.Fatalf("decapsulated packet got XDP action %d, want a forwarding action", action)
	}

	if len(out) != ethHdrLen+len(inner) {
		t.Fatalf("decapsulated frame length = %d, want %d", len(out), ethHdrLen+len(inner))
	}

	if proto := binary.BigEndian.Uint16(out[12:14]); proto != 0x0800 {
		t.Fatalf("ethertype = %#04x, want 0x0800 (IPv4)", proto)
	}

	if !bytes.Equal(out[ethHdrLen:], inner) {
		t.Fatalf("inner packet altered by decapsulation:\n got %x\nwant %x", out[ethHdrLen:], inner)
	}
}

func putForwardingUplinkPDRv6Outer(t *testing.T, obj *BpfObjects, teid uint32) {
	t.Helper()

	pdr := PdrInfo{
		OuterHeaderRemoval: 1,
		IMSI:               "001010000000001",
		Far:                FarInfo{Action: 0x02},
		Qer:                QerInfo{GateStatusUL: 0, MaxBitrateUL: 0},
		UEIPv4:             canonicalUEv4,
		UEIPv6Prefix:       canonicalUEv6Prefix,
	}
	if err := obj.PutPdrUplink(teid, pdr); err != nil {
		t.Fatalf("install uplink PDR: %v", err)
	}
}

func TestNonGTPOnN3IsNotDownlink(t *testing.T) {
	requireProgTestRun(t)

	const (
		teid = 0x4E334E36
		qfi  = 3
	)

	ueIP := [4]byte{10, 45, 0, 2}
	serverV6 := [16]byte{0x20, 0x01, 0x48, 0x60, 0x48, 0x60, 0, 0, 0, 0, 0, 0, 0, 0, 0x88, 0x88}

	addVethPair(t, t2N3Dev, t2N3Peer)

	other := ifByName(t, t2N3Dev).Index

	tests := []struct {
		name           string
		n3, n6         int
		frame          []byte
		inner          []byte
		wantEncapsulat bool
	}{
		{
			name: "IPv6 arriving on N3 is passed to the stack",
			n3:   1, n6: other,
			inner: ipv6Packet(serverV6, testUEv6, 17, udpDatagram(4000, 53, nil)),
		},
		{
			name: "IPv4 arriving on N3 is passed to the stack",
			n3:   1, n6: other,
			inner: ipv4Packet([4]byte{8, 8, 8, 8}, ueIP, 17, udpDatagram(4000, 53, nil)),
		},
		{
			name: "IPv6 arriving on N6 is tunnelled",
			n3:   other, n6: 1,
			inner:          ipv6Packet(serverV6, testUEv6, 17, udpDatagram(4000, 53, nil)),
			wantEncapsulat: true,
		},
		{
			name: "IPv6 on a shared interface is tunnelled",
			n3:   1, n6: 1,
			inner:          ipv6Packet(serverV6, testUEv6, 17, udpDatagram(4000, 53, nil)),
			wantEncapsulat: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			obj := loadProgram(t, tc.n3, tc.n6)

			pdr := ipv4OuterDownlinkPDR(teid, testUPFN3IP, testGNBIP, qfi)

			if err := obj.PutPdrDownlink(netip.MustParseAddr("2001:db8::"), pdr); err != nil {
				t.Fatalf("install downlink IPv6 PDR: %v", err)
			}

			if err := obj.PutPdrDownlink(netip.AddrFrom4(ueIP), pdr); err != nil {
				t.Fatalf("install downlink IPv4 PDR: %v", err)
			}

			etherType := uint16(0x86DD)
			if tc.inner[0]>>4 == 4 {
				etherType = 0x0800
			}

			frame := ethFrame(etherType, tc.inner)

			action, out := runXDPOut(t, obj.UpfEntryFunc, frame)

			if tc.wantEncapsulat {
				if len(out) != ethHdrLen+gtpV4EncapLen+len(tc.inner) {
					t.Fatalf("frame was not tunnelled: output is %d bytes, want %d (XDP action %d)", len(out), ethHdrLen+gtpV4EncapLen+len(tc.inner), action)
				}

				return
			}

			if action == ActionDrop || action == ActionAborted {
				t.Fatalf("frame got XDP action %d, want it passed to the host stack", action)
			}

			if len(out) != len(frame) {
				t.Errorf("frame was rewritten (%d bytes, sent %d): traffic on the N3 segment was given downlink treatment and tunnelled to a subscriber",
					len(out), len(frame))
			}
		})
	}
}

func putForwardingUplinkPDRAnyOuter(t *testing.T, obj *BpfObjects, teid uint32) {
	t.Helper()

	pdr := PdrInfo{
		OuterHeaderRemoval: 6,
		IMSI:               "001010000000001",
		Far:                FarInfo{Action: 0x02},
		Qer:                QerInfo{GateStatusUL: 0, MaxBitrateUL: 0},
		UEIPv4:             canonicalUEv4,
		UEIPv6Prefix:       canonicalUEv6Prefix,
	}
	if err := obj.PutPdrUplink(teid, pdr); err != nil {
		t.Fatalf("install uplink PDR: %v", err)
	}
}

// TS 29.244 Table 8.2.64-1 value 6 ("GTP-U/UDP/IP"), NOTE 4: one F-TEID the
// gNB may reach over either transport family.
func TestGTPDecapsulationFamilyAgnosticOuterHeaderRemoval(t *testing.T) {
	requireProgTestRun(t)

	const teid = 0x51525354

	inner := innerIPv4UDP([4]byte{8, 8, 8, 8}, 53)

	for _, tc := range []struct {
		name  string
		frame []byte
	}{
		{"IPv4 transport", uplinkGPDU(teid, inner)},
		{"IPv6 transport", uplinkGPDUv6(teid, inner)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := loadN3N6Program(t)
			putForwardingUplinkPDRAnyOuter(t, obj, teid)

			action, out := runXDPOut(t, obj.UpfEntryFunc, tc.frame)

			if action == ActionDrop || action == ActionAborted {
				t.Fatalf("got XDP action %d, want a forwarding action: a PDR pinned to neither family must decapsulate both", action)
			}

			if !bytes.Equal(out[ethHdrLen:], inner) {
				t.Fatalf("inner packet altered by decapsulation:\n got %x\nwant %x", out[ethHdrLen:], inner)
			}
		})
	}
}

// TS 29.281 §7.3.1, §4.4.2.4, §4.4.3.4
func TestGTPErrorIndicationOnUnknownTEIDWithOuterIPv4Options(t *testing.T) {
	requireProgTestRun(t)

	obj := loadN3N6Program(t)

	const (
		teid               = 0x21222397
		gtpErrorIndication = 26
	)

	for _, tc := range []struct {
		name    string
		options []byte
	}{
		{"record route", []byte{7, 8, 4, 0, 10, 0, 0, 1}},
		{"maximum header", bytes.Repeat([]byte{1}, 40)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := optionedTrigger(testGNBIP, testUPFN3IP, tc.options,
				udpDatagram(GTPUDPPort, GTPUDPPort, gtpHeader(teid, innerIPv4UDP([4]byte{8, 8, 8, 8}, 53))))

			action, out := runXDPOut(t, obj.UpfEntryFunc, in)

			if action != ActionTx {
				t.Fatalf("unknown-TEID G-PDU with outer IPv4 options got XDP action %d, want ActionTx (%d) (TS 29.281 §7.3.1)", action, ActionTx)
			}

			assertReplyIPv4Header(t, out, 24, GTPUDPPort, GTPUDPPort)

			gtp := out[ethHdrLen+20+8:]

			if gtp[0] != 0x32 {
				t.Errorf("GTP flags = %#x, want 0x32 (version 1, PT 1, S 1)", gtp[0])
			}

			if gtp[1] != gtpErrorIndication {
				t.Errorf("GTP message type = %d, want %d (Error Indication)", gtp[1], gtpErrorIndication)
			}

			if got := binary.BigEndian.Uint16(gtp[2:4]); got != 16 {
				t.Errorf("GTP message length = %d, want 16", got)
			}

			if hdrTeid := binary.BigEndian.Uint32(gtp[4:8]); hdrTeid != 0 {
				t.Errorf("Error Indication header TEID = %#x, want 0", hdrTeid)
			}

			if gtp[12] != 16 {
				t.Errorf("first IE type = %d, want 16 (TEID Data I)", gtp[12])
			}

			if ieTeid := binary.BigEndian.Uint32(gtp[13:17]); ieTeid != teid {
				t.Errorf("TEID Data I = %#x, want %#x (the triggering TEID)", ieTeid, uint32(teid))
			}

			if gtp[17] != 133 || binary.BigEndian.Uint16(gtp[18:20]) != 4 {
				t.Errorf("second IE = type %d length %d, want 133 length 4 (GTP-U Peer Address)", gtp[17], binary.BigEndian.Uint16(gtp[18:20]))
			}

			if !bytes.Equal(gtp[20:24], testUPFN3IP[:]) {
				t.Errorf("GTP-U Peer Address = %v, want %v (the UPF)", gtp[20:24], testUPFN3IP)
			}
		})
	}
}
