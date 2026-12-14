// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package smf_test

import (
	"slices"
	"testing"
	"time"

	"github.com/ellanetworks/core/nas/fgs"
)

func TestSMProcedureTimersExtendedForNBN1(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	s := newTestSMF(pcf, store, upf, amfCb)
	supi := testSUPI()

	amfCb.mu.Lock()
	amfCb.nbIoT = true
	amfCb.extendedNASTimers = true
	amfCb.mu.Unlock()

	if got := s.T3591ForTest(supi); got != 196*time.Second {
		t.Fatalf("T3591 %v for a UE in NB-N1 mode, want 196s", got)
	}

	if got := s.T3592ForTest(supi); got != 196*time.Second {
		t.Fatalf("T3592 %v for a UE in NB-N1 mode, want 196s", got)
	}
}

func TestNBN1SessionGetsNoQoSFlow(t *testing.T) {
	s, pcf, _, amfCb, ref := fiveGVoiceFixture(t)

	amfCb.mu.Lock()
	amfCb.nbIoT = true
	amfCb.mu.Unlock()

	pushRules(t, s, ref, voiceRule())

	if r := pcf.reportedRules(); !slices.Equal(r, []string{"af;1#1"}) {
		t.Fatalf("reported rules %v, want the voice rule failed: a PDU session in NB-N1 mode has only the default QoS rule (TS 24.501 §5.3.21)", r)
	}

	amfCb.mu.Lock()
	defer amfCb.mu.Unlock()

	if len(amfCb.modifyCalls) != 0 {
		t.Fatalf("%d PDU session modifications sent, want none", len(amfCb.modifyCalls))
	}
}

func TestMovingIntoNBN1DeletesTheNonDefaultQoSRules(t *testing.T) {
	s, _, _, amfCb, ref := activeFiveGVoice(t)

	amfCb.mu.Lock()
	amfCb.nbIoT = true
	amfCb.mu.Unlock()

	s.RATChanged(ref)

	c := waitFlowModifications(t, amfCb, 2)[1]
	cmd := flowCommand(t, c)

	if len(cmd.QoSRules) != 1 || cmd.QoSRules[0].OperationCode != fgs.QoSRuleOpDelete ||
		len(cmd.QoSFlowDescriptions) != 1 || cmd.QoSFlowDescriptions[0].OperationCode != fgs.QoSFlowOpDelete {
		t.Fatalf("command %+v, want the voice rule and its flow deleted: a PDU session in NB-N1 mode keeps only the default QoS rule (TS 24.501 §6.2.5.1.1.2)", cmd)
	}

	if tr := modifyTransfer(t, c); len(tr.QosFlowToRelease) != 1 || tr.QosFlowToRelease[0].QosFlowIdentifier != voiceQFI {
		t.Fatalf("N2 release list %+v, want QFI %d released", tr.QosFlowToRelease, voiceQFI)
	}
}
