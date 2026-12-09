// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package lpp

import (
	"encoding/hex"
	"testing"

	"github.com/ellanetworks/core/decoder/nas/eps"
)

func TestRegisteredDecoderRendersGenericNASTransportLPP(t *testing.T) {
	raw, err := hex.DecodeString("0768010006d002000021c0650101")
	if err != nil {
		t.Fatal(err)
	}

	msg := eps.DecodeEPSNASMessage(raw)
	if msg.EMMMessage == nil || msg.EMMMessage.DownlinkGenericNASTransport == nil {
		t.Fatalf("EMM = %+v", msg.EMMMessage)
	}

	pdu, ok := msg.EMMMessage.DownlinkGenericNASTransport.GenericMessageContainer.LppMessage.(*PDU)
	if !ok || pdu.Decoded == nil {
		t.Errorf("LPP message not decoded: %+v", msg.EMMMessage.DownlinkGenericNASTransport.GenericMessageContainer.LppMessage)
	}
}
