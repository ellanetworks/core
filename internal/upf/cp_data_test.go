// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upf

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestUplinkGPDUOnS1UHasNoExtensionHeader(t *testing.T) {
	packet := []byte{0x45, 0x00, 0x00, 0x14}

	pdu := uplinkGPDU(0x01020304, 9, true, packet)

	if pdu[0] != 0x30 || pdu[1] != 0xff {
		t.Fatalf("header = % x, want version 1, PT 1, no optional fields, G-PDU", pdu[:2])
	}

	if got := binary.BigEndian.Uint16(pdu[2:4]); int(got) != len(packet) {
		t.Fatalf("length = %d, want %d", got, len(packet))
	}

	if got := binary.BigEndian.Uint32(pdu[4:8]); got != 0x01020304 {
		t.Fatalf("TEID = %#x, want 0x01020304", got)
	}

	if !bytes.Equal(pdu[8:], packet) {
		t.Fatalf("payload = % x, want % x", pdu[8:], packet)
	}
}

func TestUplinkGPDUOnN3CarriesThePDUSessionContainer(t *testing.T) {
	packet := []byte{0x60, 0x00, 0x00, 0x00, 0x00, 0x08}

	pdu := uplinkGPDU(0xAABBCCDD, 0x45, false, packet)

	if pdu[0]&0x04 == 0 {
		t.Fatalf("flags = %#x, want the extension header flag set", pdu[0])
	}

	if got := binary.BigEndian.Uint16(pdu[2:4]); int(got) != 8+len(packet) {
		t.Fatalf("length = %d, want %d", got, 8+len(packet))
	}

	if got := binary.BigEndian.Uint32(pdu[4:8]); got != 0xAABBCCDD {
		t.Fatalf("TEID = %#x, want 0xaabbccdd", got)
	}

	if pdu[11] != 0x85 || pdu[12] != 1 {
		t.Fatalf("extension = % x, want a one-unit PDU session container", pdu[11:13])
	}

	if pdu[13]>>4 != 1 {
		t.Fatalf("PDU type = %d, want 1 (UL PDU session information)", pdu[13]>>4)
	}

	if pdu[14] != 0x05 {
		t.Fatalf("QFI = %#x, want 0x05 (only the 6 QFI bits)", pdu[14])
	}

	if pdu[15] != 0 {
		t.Fatalf("next extension header type = %#x, want none", pdu[15])
	}

	if !bytes.Equal(pdu[16:], packet) {
		t.Fatalf("payload = % x, want % x", pdu[16:], packet)
	}
}
