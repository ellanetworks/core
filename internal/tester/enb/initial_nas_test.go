// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package enb_test

import (
	"bytes"
	"testing"

	"github.com/ellanetworks/core/internal/tester/enb"
	"github.com/ellanetworks/core/internal/tester/gnb"
	"github.com/ellanetworks/core/ngap"
)

type initialNASRecorder struct {
	noted []byte
}

func (r *initialNASRecorder) SendDownlinkNAS([]byte, int64, int64) error { return nil }

func (r *initialNASRecorder) RRCRelease() {}

func (r *initialNASRecorder) NoteInitialNAS(pdu []byte) { r.noted = pdu }

func (r *initialNASRecorder) ExpectedKgNB() ([32]byte, bool, error) { return [32]byte{}, false, nil }

func TestInitialUEMessagePinsTheKgNBFreshness(t *testing.T) {
	n := &enb.NgeNB{GnodeB: &gnb.GnodeB{MCC: testMCC, MNC: testMNC, TAC: testTAC}, EnbID: testEnbID}
	ue := &initialNASRecorder{}
	n.AddUE(7, ue)

	pdu := []byte{0x7e, 0x01, 0x02, 0x03, 0x04, 0x05, 0x7e, 0x00, 0x4c}
	_ = n.SendInitialUEMessage(pdu, 7, nil, ngap.RRCCauseMTAccess)

	if !bytes.Equal(ue.noted, pdu) {
		t.Fatalf("noted initial NAS % x, want % x", ue.noted, pdu)
	}
}
