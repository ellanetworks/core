// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1ap

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/per/ap"
	"github.com/ellanetworks/core/s1ap"
)

var targetGlobalENBID = s1ap.GlobalENBID{
	PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10},
	ENBID:        s1ap.ENBID{MacroENBID: s1ap.Ptr(s1ap.MacroENBID(2))},
}

func handoverUE(t *testing.T, m *mme.MME) (*mme.UeContext, *captureConn, *captureConn) {
	t.Helper()

	ue, source := securedUE(t, m)
	p := testPDN(ue)
	p.Apn = "internet"
	p.Qci, p.Arp = 9, models.Arp{PriorityLevel: 8}
	p.SgwFTEID = models.FTEID{TEID: 0x1111, Addr: netip.AddrFrom4([4]byte{10, 0, 0, 1})}

	ue.SetUESecurityCapability(eps.UENetworkCapability{EEA: 0xe0, EIA: 0xe0}, nil, mme.MintAuthProofForAttachRequest())

	ue.Ambr = &models.Ambr{Uplink: models.MustParseBitRate("1 Gbps"), Downlink: models.MustParseBitRate("1 Gbps")}
	ue.SetNCCForTest(1)

	var nh [32]byte
	for i := range nh {
		nh[i] = byte(0x40 + i)
	}

	ue.SetNHForTest(nh)

	target := &captureConn{}

	m.RegisterENBByIDForTest(targetGlobalENBID, target)

	return ue, source, target
}

func sampleHandoverRequired(ue *mme.UeContext) *s1ap.HandoverRequired {
	return &s1ap.HandoverRequired{
		MMEUES1APID:    ue.Conn().MMEUES1APID,
		ENBUES1APID:    ue.Conn().ENBUES1APID(),
		HandoverType:   s1ap.HandoverTypeIntraLTE,
		Cause:          s1ap.Ptr(s1ap.CauseRadioNetworkHandoverDesirableForRadio.Cause()),
		TargetID:       s1ap.TargetID{TargeteNBID: &s1ap.TargeteNBID{GlobalENBID: targetGlobalENBID, SelectedTAI: s1ap.TAI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: 1}}},
		SourceToTarget: s1ap.TransparentContainer{0x01, 0x02, 0x03},
	}
}

func mustMarshal(t *testing.T, marshal func() ([]byte, error)) []byte {
	t.Helper()

	b, err := marshal()
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func successfulValue(t *testing.T, b []byte) []byte {
	t.Helper()

	pdu, err := s1ap.Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}

	return pdu.(*s1ap.SuccessfulOutcome).Value
}

func unsuccessfulValue(t *testing.T, b []byte) []byte {
	t.Helper()

	pdu, err := s1ap.Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}

	return pdu.(*s1ap.UnsuccessfulOutcome).Value
}

func lastPDU(t *testing.T, cc *captureConn) s1ap.PDU {
	t.Helper()

	cc.mu.Lock()
	n := len(cc.sent)

	var raw []byte
	if n > 0 {
		raw = append([]byte(nil), cc.sent[n-1]...)
	}
	cc.mu.Unlock()

	if raw == nil {
		t.Fatal("no S1AP message captured")
	}

	pdu, err := s1ap.Unmarshal(raw)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	return pdu
}

func targetMMEUEID(t *testing.T, target *captureConn) s1ap.MMEUES1APID {
	t.Helper()

	req, ok := lastPDU(t, target).(*s1ap.InitiatingMessage)
	if !ok || req.ProcedureCode != s1ap.ProcHandoverResourceAllocation {
		t.Fatalf("expected HANDOVER REQUEST to target, got %T", lastPDU(t, target))
	}

	hoReq, err := s1ap.ParseHandoverRequest(req.Value)
	if err != nil {
		t.Fatalf("parse HANDOVER REQUEST: %v", err)
	}

	return hoReq.MMEUES1APID
}

func driveToPrepared(t *testing.T, m *mme.MME, ue *mme.UeContext, source, target *captureConn) (s1ap.MMEUES1APID, s1ap.ENBUES1APID) {
	t.Helper()

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	if target.count() != 1 {
		t.Fatalf("expected one HANDOVER REQUEST to the target, got %d", target.count())
	}

	targetMME := targetMMEUEID(t, target)

	const targetENBUEID s1ap.ENBUES1APID = 55

	ack := &s1ap.HandoverRequestAcknowledge{
		MMEUES1APID: s1ap.Ptr(targetMME),
		ENBUES1APID: s1ap.Ptr(targetENBUEID),
		ERABAdmitted: []s1ap.ERABAdmittedItem{{
			ERABID:                s1ap.ERABID(mme.DefaultERABID),
			TransportLayerAddress: ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 2}),
			GTPTEID:               0x99,
		}},
		TargetToSource: s1ap.TransparentContainer{0xaa},
	}

	handleHandoverRequestAcknowledge(context.Background(), m, mme.NewRadioForTest(target), successfulValue(t, mustMarshal(t, ack.Marshal)))

	return targetMME, targetENBUEID
}

func TestHandoverHappyPath(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	sourceMME := ue.Conn().MMEUES1APID
	sourceENB := ue.Conn().ENBUES1APID()

	wantNH, err := ue.DeriveNextNHForTest()
	if err != nil {
		t.Fatal(err)
	}

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	req, ok := lastPDU(t, target).(*s1ap.InitiatingMessage)
	if !ok || req.ProcedureCode != s1ap.ProcHandoverResourceAllocation {
		t.Fatalf("expected HANDOVER REQUEST to target, got %T", lastPDU(t, target))
	}

	hoReq, err := s1ap.ParseHandoverRequest(req.Value)
	if err != nil {
		t.Fatalf("parse HANDOVER REQUEST: %v", err)
	}

	targetMME := hoReq.MMEUES1APID

	if targetMME == sourceMME || len(hoReq.ERABToBeSetup) != 1 ||
		hoReq.ERABToBeSetup[0].GTPTEID != 0x1111 || hoReq.SecurityContext.NextHopChainingCount != 2 {
		t.Fatalf("HANDOVER REQUEST = %+v (source-mme-id %d)", hoReq, sourceMME)
	}

	if s1ap.SecurityKey(wantNH) != hoReq.SecurityContext.NextHopParameter {
		t.Fatal("HANDOVER REQUEST carried the wrong Next Hop")
	}

	if fsm := m.Session.(*fakeSessionManager); fsm.modifiedENB != (models.FTEID{}) {
		t.Fatalf("user plane switched during preparation: %+v", fsm.modifiedENB)
	}

	const targetENBUEID s1ap.ENBUES1APID = 55

	ack := &s1ap.HandoverRequestAcknowledge{
		MMEUES1APID: s1ap.Ptr(targetMME),
		ENBUES1APID: s1ap.Ptr(targetENBUEID),
		ERABAdmitted: []s1ap.ERABAdmittedItem{{
			ERABID:                s1ap.ERABID(mme.DefaultERABID),
			TransportLayerAddress: ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 2}),
			GTPTEID:               0x99,
		}},
		TargetToSource: s1ap.TransparentContainer{0xaa},
	}

	handleHandoverRequestAcknowledge(context.Background(), m, mme.NewRadioForTest(target), successfulValue(t, mustMarshal(t, ack.Marshal)))

	cmd, ok := lastPDU(t, source).(*s1ap.SuccessfulOutcome)
	if !ok || cmd.ProcedureCode != s1ap.ProcHandoverPreparation {
		t.Fatalf("expected HANDOVER COMMAND to source, got %T", lastPDU(t, source))
	}

	if hoCmd, err := s1ap.ParseHandoverCommand(cmd.Value); err != nil || hoCmd.MMEUES1APID != sourceMME || hoCmd.ENBUES1APID != sourceENB {
		t.Fatalf("HANDOVER COMMAND addressed wrong source: %+v err %v", hoCmd, err)
	}

	if fsm := m.Session.(*fakeSessionManager); fsm.modifiedENB != (models.FTEID{}) {
		t.Fatalf("user plane switched before notify: %+v", fsm.modifiedENB)
	}

	st := &s1ap.ENBStatusTransfer{MMEUES1APID: sourceMME, ENBUES1APID: sourceENB, Container: s1ap.StatusTransferContainer{0xde, 0xad}}
	handleENBStatusTransfer(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, st.Marshal)))

	mst, ok := lastPDU(t, target).(*s1ap.InitiatingMessage)
	if !ok || mst.ProcedureCode != s1ap.ProcMMEStatusTransfer {
		t.Fatalf("expected MME STATUS TRANSFER to target, got %T", lastPDU(t, target))
	}

	parsedMST, err := s1ap.ParseMMEStatusTransfer(mst.Value)
	if err != nil || parsedMST.MMEUES1APID != targetMME || parsedMST.ENBUES1APID != targetENBUEID {
		t.Fatalf("MME STATUS TRANSFER = %+v, err %v", parsedMST, err)
	}

	notify := &s1ap.HandoverNotify{
		MMEUES1APID: targetMME,
		ENBUES1APID: targetENBUEID,
		EUTRANCGI:   s1ap.Ptr(s1ap.EUTRANCGI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, CellID: 1}),
		TAI:         s1ap.Ptr(s1ap.TAI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: 1}),
	}
	handleHandoverNotify(context.Background(), m, mme.NewRadioForTest(target), initiatingValue(t, mustMarshal(t, notify.Marshal)))

	wantFTEID := models.FTEID{TEID: 0x99, Addr: netip.AddrFrom4([4]byte{10, 4, 0, 2})}
	if fsm := m.Session.(*fakeSessionManager); fsm.modifiedENB != wantFTEID {
		t.Fatalf("ModifyEPSSession eNB F-TEID = %+v, want %+v", fsm.modifiedENB, wantFTEID)
	}

	if ue.Conn().Conn() != target || ue.Conn().MMEUES1APID != targetMME || ue.Conn().ENBUES1APID() != targetENBUEID || testPDN(ue).EnbFTEID != wantFTEID {
		t.Fatalf("association not moved to the target connection: conn=%v mme-id=%d enb-id=%d", ue.Conn().Conn() == target, ue.Conn().MMEUES1APID, ue.Conn().ENBUES1APID())
	}

	if ue.NCCForTest() != 2 || ue.NHForTest() != wantNH {
		t.Fatalf("key chain not committed: ncc=%d nh-match=%v", ue.NCCForTest(), ue.NHForTest() == wantNH)
	}

	if ue.HasHandoverForTest() {
		t.Fatal("handover context not cleared after notify")
	}

	rel, ok := lastPDU(t, source).(*s1ap.InitiatingMessage)
	if !ok || rel.ProcedureCode != s1ap.ProcUEContextRelease {
		t.Fatalf("expected UE Context Release Command to source, got %T", lastPDU(t, source))
	}

	relCmd, err := s1ap.ParseUEContextReleaseCommand(rel.Value)
	if err != nil {
		t.Fatalf("source release addressed wrong id: %+v err %v", relCmd, err)
	}

	if relMME, _ := relCmd.UES1APIDs.MMEID(); relMME != sourceMME {
		t.Fatalf("source release addressed wrong id: %+v err %v", relCmd, err)
	}

	if want := s1ap.CauseRadioNetworkSuccessfulHandover.Cause(); relCmd.Cause == nil || !relCmd.Cause.Equal(want) {
		t.Fatalf("source release cause = %+v, want %+v (successful-handover)", relCmd.Cause, want)
	}

	complete := &s1ap.UEContextReleaseComplete{MMEUES1APID: s1ap.Ptr(sourceMME), ENBUES1APID: s1ap.Ptr(sourceENB)}
	HandleUEContextReleaseComplete(context.Background(), m, mme.NewRadioForTest(source), successfulValue(t, mustMarshal(t, complete.Marshal)))

	if _, ok := m.LookupUe(sourceMME); ok {
		t.Fatal("source connection not removed by its Release Complete")
	}

	if got, ok := m.LookupUe(targetMME); !ok || got != ue {
		t.Fatal("UE not found under the target id after the source release")
	}

	if ue.Conn().Conn() != target {
		t.Fatal("UE association disturbed by the source Release Complete")
	}
}

func TestHandoverRequiredNoSecurityFails(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)
	ue.SetSecuredForTest(false)

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	if target.count() != 0 {
		t.Fatalf("expected no HANDOVER REQUEST, got %d", target.count())
	}

	uo, ok := lastPDU(t, source).(*s1ap.UnsuccessfulOutcome)
	if !ok || uo.ProcedureCode != s1ap.ProcHandoverPreparation {
		t.Fatalf("expected HANDOVER PREPARATION FAILURE, got %T", lastPDU(t, source))
	}

	fail, _ := s1ap.ParseHandoverPreparationFailure(uo.Value)
	if fail.Cause == nil || !fail.Cause.Equal(causeHandoverNoSecurity) {
		t.Fatalf("cause = %+v, want authentication-failure", fail.Cause)
	}

	if ue.HasHandoverForTest() {
		t.Fatal("handover context left set on failure")
	}
}

func TestHandoverRequiredUnknownTargetFails(t *testing.T) {
	m := newTestMME(t)
	ue, source, _ := handoverUE(t, m)

	req := sampleHandoverRequired(ue)
	req.TargetID.TargeteNBID.GlobalENBID.ENBID = s1ap.ENBID{MacroENBID: s1ap.Ptr(s1ap.MacroENBID(999))}

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, req.Marshal)))

	uo, ok := lastPDU(t, source).(*s1ap.UnsuccessfulOutcome)
	if !ok {
		t.Fatalf("expected HANDOVER PREPARATION FAILURE, got %T", lastPDU(t, source))
	}

	fail, _ := s1ap.ParseHandoverPreparationFailure(uo.Value)
	if fail.Cause == nil || !fail.Cause.Equal(causeUnknownTargetID) {
		t.Fatalf("cause = %+v, want unknown-targetID", fail.Cause)
	}
}

func TestHandoverConcurrentRefused(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	if !ue.HasHandoverForTest() {
		t.Fatal("first handover did not start")
	}

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	if !ue.HasHandoverForTest() {
		t.Fatal("second handover disturbed the in-flight one")
	}

	if target.count() != 1 {
		t.Fatalf("second HANDOVER REQUIRED sent another HANDOVER REQUEST: %d", target.count())
	}
}

// TS 33.401 §7.2.8
func TestPathSwitchRefusedDuringHandover(t *testing.T) {
	m := newTestMME(t)
	ue, source, _ := handoverUE(t, m)

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	if !ue.HasHandoverForTest() {
		t.Fatal("handover did not start")
	}

	ncc, nh, conn := ue.NCCForTest(), ue.NHForTest(), ue.Conn().Conn()

	target := &captureConn{}
	handlePathSwitchRequest(context.Background(), m, mme.NewRadioForTest(target), pathSwitchValue(t, samplePathSwitchRequest(ue)))

	if target.count() != 1 {
		t.Fatalf("expected one downlink (Path Switch Failure), got %d", target.count())
	}

	parsePathSwitchFailure(t, target.sent[0])

	if ue.NCCForTest() != ncc || ue.NHForTest() != nh || ue.Conn().Conn() != conn {
		t.Fatal("Path Switch advanced the key chain or moved the association during a handover")
	}
}

func TestHandoverRefusedWhileKeyChainBusy(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	ue.SetKeyChainBusyForTest(true)

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	if ue.HasHandoverForTest() {
		t.Fatal("handover started while the key chain was busy")
	}

	if target.count() != 0 {
		t.Fatalf("handover sent a HANDOVER REQUEST while the key chain was busy: %d", target.count())
	}

	uo, ok := lastPDU(t, source).(*s1ap.UnsuccessfulOutcome)
	if !ok || uo.ProcedureCode != s1ap.ProcHandoverPreparation {
		t.Fatalf("expected HANDOVER PREPARATION FAILURE to source, got %T", lastPDU(t, source))
	}
}

func TestHandoverGuardSurvivesContextRelease(t *testing.T) {
	m := newTestMME(t)
	ue, source, _ := handoverUE(t, m)

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	if !ue.HasHandoverForTest() {
		t.Fatal("handover did not start")
	}

	m.FreeUeConn(t.Context(), ue)

	if ue.Conn() != nil {
		t.Fatal("UE not idle after release")
	}

	m.FireHandoverGuardForTest(ue)
}

func TestHandoverSupervisionTimeoutAbandons(t *testing.T) {
	m := newTestMME(t)
	m.SetHandoverGuardTimeoutForTest(5 * time.Millisecond)
	ue, source, _ := handoverUE(t, m)

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	if !hasS1HandoverProc(ue) {
		t.Fatal("handover did not begin the S1Handover procedure")
	}

	deadline := time.Now().Add(2 * time.Second)
	for hasS1HandoverProc(ue) {
		if time.Now().After(deadline) {
			t.Fatal("supervision timeout did not abandon the handover")
		}

		time.Sleep(time.Millisecond)
	}
}

func hasS1HandoverProc(ue *mme.UeContext) bool {
	for _, p := range ue.ActiveProceduresForTest() {
		if p == "S1Handover" {
			return true
		}
	}

	return false
}

func TestHandoverFailureFailsToSource(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	fail := &s1ap.HandoverFailure{MMEUES1APID: s1ap.Ptr(targetMMEUEID(t, target)), Cause: s1ap.Ptr(s1ap.CauseRadioNetworkNoRadioResourcesInTargetCell.Cause())}
	handleHandoverFailure(context.Background(), m, mme.NewRadioForTest(target), unsuccessfulValue(t, mustMarshal(t, fail.Marshal)))

	if ue.HasHandoverForTest() {
		t.Fatal("handover not cleared after failure")
	}

	uo, ok := lastPDU(t, source).(*s1ap.UnsuccessfulOutcome)
	if !ok || uo.ProcedureCode != s1ap.ProcHandoverPreparation {
		t.Fatalf("expected HANDOVER PREPARATION FAILURE to source, got %T", lastPDU(t, source))
	}

	prepFail, err := s1ap.ParseHandoverPreparationFailure(uo.Value)
	if err != nil {
		t.Fatalf("parse HANDOVER PREPARATION FAILURE: %v", err)
	}

	if want := s1ap.CauseRadioNetworkNoRadioResourcesInTargetCell.Cause(); prepFail.Cause == nil || !prepFail.Cause.Equal(want) {
		t.Fatalf("preparation failure cause = %+v, want %+v (relayed target cause)", prepFail.Cause, want)
	}

	if ue.Conn().Conn() != source {
		t.Fatal("UE association moved on a failed handover")
	}
}

func TestHandoverCancelReleasesTarget(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	targetMME, targetENBUEID := driveToPrepared(t, m, ue, source, target)

	cancel := &s1ap.HandoverCancel{MMEUES1APID: ue.Conn().MMEUES1APID, ENBUES1APID: ue.Conn().ENBUES1APID(), Cause: s1ap.Ptr(s1ap.CauseRadioNetworkPartialHandover.Cause())}
	handleHandoverCancel(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, cancel.Marshal)))

	if ue.HasHandoverForTest() {
		t.Fatal("handover not cleared after cancel")
	}

	trel, ok := lastPDU(t, target).(*s1ap.InitiatingMessage)
	if !ok || trel.ProcedureCode != s1ap.ProcUEContextRelease {
		t.Fatalf("expected UE Context Release Command to target, got %T", lastPDU(t, target))
	}

	relCmd, err := s1ap.ParseUEContextReleaseCommand(trel.Value)
	if err != nil {
		t.Fatalf("parse target release command: %v", err)
	}

	if want := s1ap.CauseRadioNetworkPartialHandover.Cause(); relCmd.Cause == nil || !relCmd.Cause.Equal(want) {
		t.Fatalf("target release cause = %+v, want %+v (relayed cancel cause)", relCmd.Cause, want)
	}

	ack, ok := lastPDU(t, source).(*s1ap.SuccessfulOutcome)
	if !ok || ack.ProcedureCode != s1ap.ProcHandoverCancel {
		t.Fatalf("expected HANDOVER CANCEL ACKNOWLEDGE to source, got %T", lastPDU(t, source))
	}

	if ue.Conn().Conn() != source {
		t.Fatal("UE association moved on a cancelled handover")
	}

	complete := &s1ap.UEContextReleaseComplete{MMEUES1APID: s1ap.Ptr(targetMME), ENBUES1APID: s1ap.Ptr(targetENBUEID)}
	HandleUEContextReleaseComplete(context.Background(), m, mme.NewRadioForTest(target), successfulValue(t, mustMarshal(t, complete.Marshal)))

	if _, ok := m.LookupUe(ue.Conn().MMEUES1APID); !ok {
		t.Fatal("UE removed by the target Release Complete")
	}
}

// TS 36.413 §8.4.5
func TestHandoverCancelDuringPreparationReleasesTarget(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	if target.count() != 1 {
		t.Fatalf("expected one HANDOVER REQUEST to the target, got %d", target.count())
	}

	cancel := &s1ap.HandoverCancel{MMEUES1APID: ue.Conn().MMEUES1APID, ENBUES1APID: ue.Conn().ENBUES1APID(), Cause: s1ap.Ptr(s1ap.CauseRadioNetworkPartialHandover.Cause())}
	handleHandoverCancel(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, cancel.Marshal)))

	if ue.HasHandoverForTest() {
		t.Fatal("handover not cleared after cancel")
	}

	trel, ok := lastPDU(t, target).(*s1ap.InitiatingMessage)
	if !ok || trel.ProcedureCode != s1ap.ProcUEContextRelease {
		t.Fatalf("expected UE Context Release Command to the preparing target, got %T", lastPDU(t, target))
	}

	relCmd, err := s1ap.ParseUEContextReleaseCommand(trel.Value)
	if err != nil {
		t.Fatalf("parse target release command: %v", err)
	}

	if relCmd.UES1APIDs.UES1APIDPair != nil {
		t.Error("a preparing target's release must use the MME-UE-S1AP-ID alone, not the pair")
	}

	if want := s1ap.CauseRadioNetworkPartialHandover.Cause(); relCmd.Cause == nil || !relCmd.Cause.Equal(want) {
		t.Fatalf("target release cause = %+v, want %+v (relayed cancel cause)", relCmd.Cause, want)
	}

	ack, ok := lastPDU(t, source).(*s1ap.SuccessfulOutcome)
	if !ok || ack.ProcedureCode != s1ap.ProcHandoverCancel {
		t.Fatalf("expected HANDOVER CANCEL ACKNOWLEDGE to source, got %T", lastPDU(t, source))
	}

	if ue.Conn().Conn() != source {
		t.Fatal("UE association moved on a cancelled handover")
	}
}

// TS 23.401 §5.5.1.2.2
func TestHandoverPartialAdmissionReleasesFailedPDN(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	second := ue.EnsurePDN(6)
	second.Apn = "ims"
	second.Qci, second.Arp = 5, models.Arp{PriorityLevel: 7}
	second.SgwFTEID = models.FTEID{TEID: 0x2222, Addr: netip.AddrFrom4([4]byte{10, 0, 0, 2})}

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	req, _ := s1ap.ParseHandoverRequest(lastPDU(t, target).(*s1ap.InitiatingMessage).Value)
	if len(req.ERABToBeSetup) != 2 {
		t.Fatalf("expected 2 E-RABs in HANDOVER REQUEST, got %d", len(req.ERABToBeSetup))
	}

	targetMME := req.MMEUES1APID

	const targetENBUEID s1ap.ENBUES1APID = 55

	ack := &s1ap.HandoverRequestAcknowledge{
		MMEUES1APID: s1ap.Ptr(targetMME),
		ENBUES1APID: s1ap.Ptr(targetENBUEID),
		ERABAdmitted: []s1ap.ERABAdmittedItem{{
			ERABID:                s1ap.ERABID(mme.DefaultERABID),
			TransportLayerAddress: ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 2}),
			GTPTEID:               0x99,
		}},
		ERABFailedToSetup: []s1ap.ERABItem{{ERABID: 6, Cause: s1ap.CauseRadioNetworkUnspecified.Cause()}},
		TargetToSource:    s1ap.TransparentContainer{0xaa},
	}
	handleHandoverRequestAcknowledge(context.Background(), m, mme.NewRadioForTest(target), successfulValue(t, mustMarshal(t, ack.Marshal)))

	cmd, _ := s1ap.ParseHandoverCommand(lastPDU(t, source).(*s1ap.SuccessfulOutcome).Value)
	if len(cmd.ERABToRelease) != 1 || cmd.ERABToRelease[0].ERABID != 6 {
		t.Fatalf("HANDOVER COMMAND release list = %+v", cmd.ERABToRelease)
	}

	notify := &s1ap.HandoverNotify{
		MMEUES1APID: targetMME,
		ENBUES1APID: targetENBUEID,
		EUTRANCGI:   s1ap.Ptr(s1ap.EUTRANCGI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, CellID: 1}),
		TAI:         s1ap.Ptr(s1ap.TAI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: 1}),
	}
	handleHandoverNotify(context.Background(), m, mme.NewRadioForTest(target), initiatingValue(t, mustMarshal(t, notify.Marshal)))

	if fsm := m.Session.(*fakeSessionManager); !fsm.released {
		t.Fatal("rejected PDN session not released")
	}

	requirePDNDisconnected(t, m, ue, 6)

	if m.LookupPDN(ue, mme.DefaultERABID) == nil {
		t.Fatal("admitted PDN connection dropped")
	}
}

func TestHandoverCancelDuringCommitIgnored(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	driveToPrepared(t, m, ue, source, target)

	ue.ForceHandoverCommittingForTest()

	targetBefore := target.count()

	cancel := &s1ap.HandoverCancel{MMEUES1APID: ue.Conn().MMEUES1APID, ENBUES1APID: ue.Conn().ENBUES1APID(), Cause: s1ap.Ptr(s1ap.CauseRadioNetworkPartialHandover.Cause())}
	handleHandoverCancel(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, cancel.Marshal)))

	if !ue.HasHandoverForTest() {
		t.Fatal("a committing handover was torn down by a late cancel")
	}

	if target.count() != targetBefore {
		t.Fatal("a late cancel released the target during the commit window")
	}

	ack, ok := lastPDU(t, source).(*s1ap.SuccessfulOutcome)
	if !ok || ack.ProcedureCode != s1ap.ProcHandoverCancel {
		t.Fatalf("expected HANDOVER CANCEL ACKNOWLEDGE, got %T", lastPDU(t, source))
	}
}

func TestHandoverGuardTimerAbandons(t *testing.T) {
	m := newTestMME(t)
	m.SetHandoverGuardTimeoutForTest(50 * time.Millisecond)

	ue, source, target := handoverUE(t, m)

	driveToPrepared(t, m, ue, source, target)

	deadline := time.Now().Add(2 * time.Second)
	for target.count() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("guard timer did not release the target")
		}

		time.Sleep(10 * time.Millisecond)
	}

	cleared := !ue.HasHandoverForTest()
	conn := ue.Conn().Conn()

	if !cleared {
		t.Fatal("handover not cleared after guard expiry")
	}

	if conn != source {
		t.Fatal("UE association moved when the handover was abandoned")
	}

	rel, ok := lastPDU(t, target).(*s1ap.InitiatingMessage)
	if !ok || rel.ProcedureCode != s1ap.ProcUEContextRelease {
		t.Fatalf("expected UE Context Release Command to target, got %T", lastPDU(t, target))
	}

	relCmd, err := s1ap.ParseUEContextReleaseCommand(rel.Value)
	if err != nil {
		t.Fatalf("parse target release command: %v", err)
	}

	if want := s1ap.CauseRadioNetworkTS1RelocOverallExpiry.Cause(); relCmd.Cause == nil || !relCmd.Cause.Equal(want) {
		t.Fatalf("target release cause = %+v, want %+v (tS1relocoverall-expiry)", relCmd.Cause, want)
	}
}

// TS 23.401 §5.5.1.2.2
func TestHandoverPartialAdmissionKeepsSurvivingPDN(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	second := ue.EnsurePDN(6)
	second.Apn = "ims"
	second.Qci, second.Arp = 5, models.Arp{PriorityLevel: 7}
	second.SgwFTEID = models.FTEID{TEID: 0x2222, Addr: netip.AddrFrom4([4]byte{10, 0, 0, 2})}

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	targetMME := targetMMEUEID(t, target)

	const targetENBUEID s1ap.ENBUES1APID = 55

	ack := &s1ap.HandoverRequestAcknowledge{
		MMEUES1APID: s1ap.Ptr(targetMME),
		ENBUES1APID: s1ap.Ptr(targetENBUEID),
		ERABAdmitted: []s1ap.ERABAdmittedItem{{
			ERABID:                6,
			TransportLayerAddress: ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 2}),
			GTPTEID:               0x99,
		}},
		ERABFailedToSetup: []s1ap.ERABItem{{ERABID: s1ap.ERABID(mme.DefaultERABID), Cause: s1ap.CauseRadioNetworkUnspecified.Cause()}},
		TargetToSource:    s1ap.TransparentContainer{0xaa},
	}
	handleHandoverRequestAcknowledge(context.Background(), m, mme.NewRadioForTest(target), successfulValue(t, mustMarshal(t, ack.Marshal)))

	notify := &s1ap.HandoverNotify{
		MMEUES1APID: targetMME,
		ENBUES1APID: targetENBUEID,
		EUTRANCGI:   s1ap.Ptr(s1ap.EUTRANCGI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, CellID: 1}),
		TAI:         s1ap.Ptr(s1ap.TAI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: 1}),
	}
	handleHandoverNotify(context.Background(), m, mme.NewRadioForTest(target), initiatingValue(t, mustMarshal(t, notify.Marshal)))

	requirePDNDisconnected(t, m, ue, mme.DefaultERABID)

	if p := m.LookupPDN(ue, mme.DefaultERABID); p != nil {
		m.DeactivatePDN(context.Background(), ue, p, models.ReleaseFor(models.ReleaseUERequested))
	}

	survivor := m.LookupPDN(ue, 6)
	if survivor == nil {
		t.Fatal("the admitted PDN connection must survive the handover")
	}

	if survivor.EnbFTEID.TEID != 0x99 {
		t.Errorf("survivor downlink not switched to the target: %+v", survivor.EnbFTEID)
	}

	if ue.BearerReleaseOnly(survivor) {
		t.Error("releasing the last remaining PDN connection must not be treated as bearer-only")
	}
}

func handoverNotify(targetMME s1ap.MMEUES1APID, targetENB s1ap.ENBUES1APID) *s1ap.HandoverNotify {
	return &s1ap.HandoverNotify{
		MMEUES1APID: targetMME,
		ENBUES1APID: targetENB,
		EUTRANCGI:   s1ap.Ptr(s1ap.EUTRANCGI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, CellID: 1}),
		TAI:         s1ap.Ptr(s1ap.TAI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: 1}),
	}
}

// TS 36.413 §10.6
func TestHandoverNotifyUnknownMMEUES1APIDSendsErrorIndication(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	_, targetENB := driveToPrepared(t, m, ue, source, target)

	const unknownMME s1ap.MMEUES1APID = 0xFFFF00
	if _, ok := m.LookupUe(unknownMME); ok {
		t.Fatalf("test precondition: MME-UE-S1AP-ID %d must be unallocated", unknownMME)
	}

	before := target.count()

	handleHandoverNotify(context.Background(), m, mme.NewRadioForTest(target), initiatingValue(t, mustMarshal(t, handoverNotify(unknownMME, targetENB).Marshal)))

	if target.count() != before+1 {
		t.Fatalf("expected one Error Indication to the target, got %d PDU(s)", target.count()-before)
	}

	ind := parseOutboundErrorIndication(t, target.sent[before])

	if ind.MMEUES1APID == nil || *ind.MMEUES1APID != unknownMME {
		t.Fatalf("Error Indication MME-UE-S1AP-ID = %v, want %d", ind.MMEUES1APID, unknownMME)
	}

	if ind.ENBUES1APID == nil || *ind.ENBUES1APID != targetENB {
		t.Fatalf("Error Indication eNB-UE-S1AP-ID = %v, want %d", ind.ENBUES1APID, targetENB)
	}

	if ind.Cause == nil || !ind.Cause.Equal(causeUnknownMMEUES1APID) {
		t.Fatalf("Error Indication cause = %v, want unknown-mme-ue-s1ap-id", ind.Cause)
	}

	if ue.HasHandoverForTest() {
		t.Fatal("the target connection holding the received eNB-UE-S1AP-ID was not released locally")
	}

	if ue.Conn() == nil || ue.Conn().ConnForTest() != source {
		t.Fatal("the UE's connection on the source S1 interface was released by a message from the target")
	}
}

// TS 36.413 §10.6
func TestHandoverNotifyInconsistentENBUES1APIDSendsErrorIndication(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	targetMME, targetENB := driveToPrepared(t, m, ue, source, target)

	const wrongENB s1ap.ENBUES1APID = 77
	if wrongENB == targetENB {
		t.Fatal("test precondition: wrongENB must differ from the prepared target eNB-UE-S1AP-ID")
	}

	before := target.count()

	handleHandoverNotify(context.Background(), m, mme.NewRadioForTest(target), initiatingValue(t, mustMarshal(t, handoverNotify(targetMME, wrongENB).Marshal)))

	if target.count() != before+1 {
		t.Fatalf("expected one Error Indication to the target, got %d PDU(s)", target.count()-before)
	}

	ind := parseOutboundErrorIndication(t, target.sent[before])

	if ind.MMEUES1APID == nil || *ind.MMEUES1APID != targetMME {
		t.Fatalf("Error Indication MME-UE-S1AP-ID = %v, want %d", ind.MMEUES1APID, targetMME)
	}

	if ind.ENBUES1APID == nil || *ind.ENBUES1APID != wrongENB {
		t.Fatalf("Error Indication eNB-UE-S1AP-ID = %v, want %d", ind.ENBUES1APID, wrongENB)
	}

	if ind.Cause == nil || ind.Cause.RadioNetwork == nil {
		t.Fatalf("Error Indication cause = %v, want a radio-network cause", ind.Cause)
	}

	if fsm := m.Session.(*fakeSessionManager); fsm.modifiedENB != (models.FTEID{}) {
		t.Fatalf("user plane switched for an inconsistent Handover Notify: %+v", fsm.modifiedENB)
	}

	if ue.HasHandoverForTest() {
		t.Fatal("the target connection holding the received MME-UE-S1AP-ID was not released locally")
	}

	if ue.Conn() == nil || ue.Conn().ConnForTest() != source {
		t.Fatal("the UE's connection on the source S1 interface was released by a message from the target")
	}
}

// TS 36.413 §10.6
func TestHandoverNotifyStaleDuplicateAfterCompletion(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	targetMME, targetENB := driveToPrepared(t, m, ue, source, target)

	notify := initiatingValue(t, mustMarshal(t, handoverNotify(targetMME, targetENB).Marshal))
	handleHandoverNotify(context.Background(), m, mme.NewRadioForTest(target), notify)

	if ue.Conn() == nil || ue.Conn().MMEUES1APID != targetMME || ue.Conn().ENBUES1APID() != targetENB {
		t.Fatal("handover did not complete onto the target")
	}

	before := target.count()

	handleHandoverNotify(context.Background(), m, mme.NewRadioForTest(target), notify)

	if target.count() != before {
		t.Fatalf("stale Handover Notify drew %d response PDU(s); expected none", target.count()-before)
	}

	if ue.Conn() == nil || ue.Conn().MMEUES1APID != targetMME || ue.Conn().ENBUES1APID() != targetENB {
		t.Fatal("live UE torn down by a stale Handover Notify")
	}
}

func TestHandoverTargetConnLossAborts(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	targetMME, _ := driveToPrepared(t, m, ue, source, target)

	if _, ok := m.LookupUe(targetMME); !ok {
		t.Fatal("target connection not registered during preparation")
	}

	m.ReclaimUEsOnConnLossForTest(target)

	if ue.HasHandoverForTest() {
		t.Fatal("handover not aborted when the target association dropped")
	}

	if _, ok := m.LookupUe(targetMME); ok {
		t.Fatal("target connection not removed when its association dropped")
	}

	if ue.Conn() == nil || ue.Conn().Conn() != source {
		t.Fatal("UE not left on its source after the target association dropped")
	}
}

func TestHandoverSourceConnLossReclaims(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	targetMME, _ := driveToPrepared(t, m, ue, source, target)

	m.ReclaimUEsOnConnLossForTest(source)

	if _, ok := m.LookupUe(targetMME); ok {
		t.Fatal("target connection not dropped when the source association dropped")
	}

	got, ok := m.LookupUeByIMSI(ue.IMSI())
	if !ok || got != ue || got.Connected() {
		t.Fatal("UE not reclaimed to ECM-IDLE on source association loss")
	}

	if got.HasHandoverForTest() {
		t.Fatal("handover not cleared on source association loss")
	}

	m.RemoveUe(context.Background(), ue)
}

func TestHandoverTargetResetAborts(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	targetMME, _ := driveToPrepared(t, m, ue, source, target)

	cause := s1ap.CauseMiscControlProcessingOverload.Cause()
	handleReset(context.Background(), m, mme.NewRadioForTest(target), resetValue(t, &s1ap.Reset{Cause: s1ap.Ptr(cause), ResetType: s1ap.ResetType{S1Interface: s1ap.Ptr(s1ap.ResetAllResetAll)}}))

	if ue.HasHandoverForTest() {
		t.Fatal("handover not aborted by a reset on the target eNB")
	}

	if _, ok := m.LookupUe(targetMME); ok {
		t.Fatal("target connection not removed by the target reset")
	}

	if ue.Conn() == nil || ue.Conn().Conn() != source {
		t.Fatal("UE not left on its source after a reset on the target eNB")
	}
}

func TestHandoverSourceConnLossReleasesTarget(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	driveToPrepared(t, m, ue, source, target)
	before := target.count()

	m.ReclaimUEsOnConnLossForTest(source)

	if target.count() != before+1 {
		t.Fatalf("target not released on source loss: count %d -> %d", before, target.count())
	}

	rel, ok := lastPDU(t, target).(*s1ap.InitiatingMessage)
	if !ok || rel.ProcedureCode != s1ap.ProcUEContextRelease {
		t.Fatalf("expected UE Context Release Command to target, got %T", lastPDU(t, target))
	}

	m.RemoveUe(context.Background(), ue)
}

func TestHandoverNotifyUEReleasedDuringSwitch(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	targetMME, targetENB := driveToPrepared(t, m, ue, source, target)

	base := m.Session.(*fakeSessionManager)
	m.Session = &hookSessionManager{fakeSessionManager: base, onModify: func() { m.FreeUeConn(t.Context(), ue) }}

	notify := &s1ap.HandoverNotify{
		MMEUES1APID: targetMME,
		ENBUES1APID: targetENB,
		EUTRANCGI:   s1ap.Ptr(s1ap.EUTRANCGI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, CellID: 1}),
		TAI:         s1ap.Ptr(s1ap.TAI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: 1}),
	}
	handleHandoverNotify(context.Background(), m, mme.NewRadioForTest(target), initiatingValue(t, mustMarshal(t, notify.Marshal)))

	if ue.Conn() != nil {
		t.Fatal("released UE resurrected onto the target by Handover Notify")
	}

	if ue.HasHandoverForTest() {
		t.Fatal("handover not cleared after the UE was released mid-switch")
	}
}

// TS 36.413 §10.4
func TestHandoverRequestAcknowledge_NoMatchingPreparation_DoesNotReleaseLiveUE(t *testing.T) {
	m := newTestMME(t)
	ue, source, _ := handoverUE(t, m)

	before := len(source.sent)

	ack := &s1ap.HandoverRequestAcknowledge{
		MMEUES1APID:    s1ap.Ptr(ue.Conn().MMEUES1APID),
		ENBUES1APID:    s1ap.Ptr(ue.Conn().ENBUES1APID()),
		ERABAdmitted:   []s1ap.ERABAdmittedItem{{ERABID: s1ap.ERABID(mme.DefaultERABID), TransportLayerAddress: ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 2}), GTPTEID: 0x99}},
		TargetToSource: s1ap.TransparentContainer{0xaa},
	}

	handleHandoverRequestAcknowledge(context.Background(), m, mme.NewRadioForTest(source), successfulValue(t, mustMarshal(t, ack.Marshal)))

	if len(source.sent) != before {
		t.Fatalf("a stale acknowledge with no matching preparation must be dropped, but %d PDU(s) were sent (a UE Context Release would drop a live UE)", len(source.sent)-before)
	}
}

func TestHandoverNHAdvancedAtPreparation(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	nh0, ncc0 := ue.NHForTest(), ue.NCCForTest()

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source),
		initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	if target.count() != 1 {
		t.Fatalf("expected a HANDOVER REQUEST to the target, got %d messages", target.count())
	}

	afterPrepare, afterPrepareNCC := ue.NHForTest(), ue.NCCForTest()

	if afterPrepare == nh0 {
		t.Fatal("preparation must advance the live NH")
	}

	if afterPrepareNCC != (ncc0+1)&0x07 {
		t.Fatalf("NCC after preparation = %d, want %d", afterPrepareNCC, (ncc0+1)&0x07)
	}

	m.FireHandoverGuardForTest(ue)

	if ue.NHForTest() != afterPrepare || ue.NCCForTest() != afterPrepareNCC {
		t.Error("an abandoned handover must not roll the key chain back")
	}
}

// TS 36.413 §8.4.5.1
func TestHandoverCancelFromTheTargetLeavesTheHandoverStanding(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	targetMME, targetENBUEID := driveToPrepared(t, m, ue, source, target)

	cancel := &s1ap.HandoverCancel{
		MMEUES1APID: targetMME,
		ENBUES1APID: targetENBUEID,
		Cause:       s1ap.Ptr(s1ap.CauseRadioNetworkPartialHandover.Cause()),
	}
	handleHandoverCancel(context.Background(), m, mme.NewRadioForTest(target), initiatingValue(t, mustMarshal(t, cancel.Marshal)))

	if !ue.HasHandoverForTest() {
		t.Fatal("the target cancelled the source's handover")
	}

	answer, ok := lastPDU(t, target).(*s1ap.InitiatingMessage)
	if !ok || answer.ProcedureCode != s1ap.ProcErrorIndication {
		t.Fatalf("last message to the target is %T, want an Error Indication", lastPDU(t, target))
	}

	if lastPDU(t, source) == nil {
		t.Fatal("no message on the source")
	}

	if ack, isAck := lastPDU(t, source).(*s1ap.SuccessfulOutcome); isAck && ack.ProcedureCode == s1ap.ProcHandoverCancel {
		t.Error("the source was told its handover had been cancelled")
	}
}

func handoverForwardingExchange(t *testing.T, directPath bool) (*s1ap.HandoverRequest, *s1ap.HandoverCommand) {
	t.Helper()

	hoReq, cmd, _ := handoverForwardingExchangeSessions(t, directPath)

	return hoReq, cmd
}

type forwardingExchange struct {
	m        *mme.MME
	ue       *mme.UeContext
	source   *captureConn
	target   *captureConn
	hoReq    *s1ap.HandoverRequest
	cmd      *s1ap.HandoverCommand
	sessions *fakeSessionManager
}

func handoverForwardingExchangeSessions(t *testing.T, directPath bool) (*s1ap.HandoverRequest, *s1ap.HandoverCommand, *fakeSessionManager) {
	t.Helper()

	x := handoverForwardingExchangeFull(t, directPath)

	return x.hoReq, x.cmd, x.sessions
}

func handoverForwardingExchangeFull(t *testing.T, directPath bool) forwardingExchange {
	t.Helper()

	sessions := &fakeSessionManager{forwardingTEID: 0xABCD}
	m := newTestMMEWithSessions(t, sessions)

	ue, source, target := handoverUE(t, m)

	required := sampleHandoverRequired(ue)
	if directPath {
		required.DirectForwardingPathAvailability = s1ap.Ptr(s1ap.DirectForwardingPathAvailable)
	}

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, required.Marshal)))

	req, ok := lastPDU(t, target).(*s1ap.InitiatingMessage)
	if !ok || req.ProcedureCode != s1ap.ProcHandoverResourceAllocation {
		t.Fatalf("expected HANDOVER REQUEST to target, got %T", lastPDU(t, target))
	}

	hoReq, err := s1ap.ParseHandoverRequest(req.Value)
	if err != nil {
		t.Fatalf("parse HANDOVER REQUEST: %v", err)
	}

	ack := &s1ap.HandoverRequestAcknowledge{
		MMEUES1APID: s1ap.Ptr(hoReq.MMEUES1APID),
		ENBUES1APID: s1ap.Ptr(s1ap.ENBUES1APID(55)),
		ERABAdmitted: []s1ap.ERABAdmittedItem{{
			ERABID:                s1ap.ERABID(mme.DefaultERABID),
			TransportLayerAddress: ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 2}),
			GTPTEID:               0x99,
			DLTransportLayerAddr:  s1ap.Ptr(ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 3})),
			DLGTPTEID:             s1ap.Ptr(s1ap.GTPTEID(0xfeed)),
		}},
		TargetToSource: s1ap.TransparentContainer{0xaa},
	}

	handleHandoverRequestAcknowledge(context.Background(), m, mme.NewRadioForTest(target), successfulValue(t, mustMarshal(t, ack.Marshal)))

	out, ok := lastPDU(t, source).(*s1ap.SuccessfulOutcome)
	if !ok || out.ProcedureCode != s1ap.ProcHandoverPreparation {
		t.Fatalf("expected HANDOVER COMMAND to source, got %T", lastPDU(t, source))
	}

	cmd, err := s1ap.ParseHandoverCommand(out.Value)
	if err != nil {
		t.Fatalf("parse HANDOVER COMMAND: %v", err)
	}

	return forwardingExchange{m: m, ue: ue, source: source, target: target, hoReq: hoReq, cmd: cmd, sessions: sessions}
}

func TestHandoverRelaysForwardingEndpointOnDirectPath(t *testing.T) {
	hoReq, cmd := handoverForwardingExchange(t, true)

	if hoReq.ERABToBeSetup[0].DataForwardingNotPossible != nil {
		t.Error("HANDOVER REQUEST still declared data forwarding not possible")
	}

	if len(cmd.ERABSubjecttoDataForwarding) != 1 {
		t.Fatalf("E-RABSubjecttoDataForwardingList has %d items, want 1", len(cmd.ERABSubjecttoDataForwarding))
	}

	item := cmd.ERABSubjecttoDataForwarding[0]
	if item.ERABID != s1ap.ERABID(mme.DefaultERABID) {
		t.Errorf("forwarded E-RAB ID = %d, want %d", item.ERABID, mme.DefaultERABID)
	}

	if item.DLGTPTEID == nil || *item.DLGTPTEID != 0xfeed {
		t.Errorf("forwarded DL GTP-TEID = %v, want 0xfeed", item.DLGTPTEID)
	}

	if got := item.DLTransportLayerAddr; got == nil || *got != ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 3}) {
		t.Errorf("forwarded DL transport layer address = %v, want 10.4.0.3", got)
	}
}

func TestHandoverWithoutDirectPathForwardsIndirectly(t *testing.T) {
	hoReq, cmd, sessions := handoverForwardingExchangeSessions(t, false)

	if hoReq.ERABToBeSetup[0].DataForwardingNotPossible != nil {
		t.Error("HANDOVER REQUEST declared data forwarding not possible, so the target allocates no endpoint")
	}

	if len(cmd.ERABSubjecttoDataForwarding) != 1 {
		t.Fatalf("E-RABSubjecttoDataForwardingList has %d items, want 1", len(cmd.ERABSubjecttoDataForwarding))
	}

	item := cmd.ERABSubjecttoDataForwarding[0]

	if item.DLGTPTEID == nil || *item.DLGTPTEID != 0xABCD {
		t.Errorf("forwarded DL GTP-TEID = %v, want the UPF's 0xABCD", item.DLGTPTEID)
	}

	if got := item.DLTransportLayerAddr; got == nil || *got != ap.TransportLayerAddressFromOctets([]byte{192, 168, 1, 1}) {
		t.Errorf("forwarded DL transport layer address = %v, want the UPF's 192.168.1.1", got)
	}

	if len(sessions.forwardingTargets) != 1 {
		t.Fatalf("the UPF was asked for %d forwarding tunnels, want 1", len(sessions.forwardingTargets))
	}

	if teid := sessions.forwardingTargets[0].TEID; teid != 0xfeed {
		t.Errorf("the forwarding tunnel points at TEID %#x, want the target's 0xfeed", teid)
	}
}

func TestHandoverWithDirectPathOpensNoForwardingTunnel(t *testing.T) {
	_, _, sessions := handoverForwardingExchangeSessions(t, true)

	if len(sessions.forwardingTargets) != 0 {
		t.Errorf("a direct forwarding path still opened %d indirect tunnels", len(sessions.forwardingTargets))
	}
}

func TestHandoverDropsHalfPopulatedForwardingTunnel(t *testing.T) {
	tests := []struct {
		name string
		item s1ap.ERABAdmittedItem
	}{
		{"dl teid without an address", s1ap.ERABAdmittedItem{
			DLGTPTEID: s1ap.Ptr(s1ap.GTPTEID(0xfeed)),
		}},
		{"dl address without a teid", s1ap.ERABAdmittedItem{
			DLTransportLayerAddr: s1ap.Ptr(ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 3})),
		}},
		{"ul teid without an address", s1ap.ERABAdmittedItem{
			ULGTPTEID: s1ap.Ptr(s1ap.GTPTEID(0xbeef)),
		}},
		{"dl address that is neither ipv4 nor ipv6", s1ap.ERABAdmittedItem{
			DLTransportLayerAddr: s1ap.Ptr(ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 3, 7})),
			DLGTPTEID:            s1ap.Ptr(s1ap.GTPTEID(0xfeed)),
		}},
		{"ul address that is neither ipv4 nor ipv6", s1ap.ERABAdmittedItem{
			ULTransportLayerAddr: s1ap.Ptr(ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 3, 7})),
			ULGTPTEID:            s1ap.Ptr(s1ap.GTPTEID(0xbeef)),
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestMME(t)
			ue, source, target := handoverUE(t, m)

			required := sampleHandoverRequired(ue)
			required.DirectForwardingPathAvailability = s1ap.Ptr(s1ap.DirectForwardingPathAvailable)

			handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, required.Marshal)))

			req, _ := lastPDU(t, target).(*s1ap.InitiatingMessage)

			hoReq, err := s1ap.ParseHandoverRequest(req.Value)
			if err != nil {
				t.Fatalf("parse HANDOVER REQUEST: %v", err)
			}

			item := tc.item
			item.ERABID = s1ap.ERABID(mme.DefaultERABID)
			item.TransportLayerAddress = ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 2})
			item.GTPTEID = 0x99

			ack := &s1ap.HandoverRequestAcknowledge{
				MMEUES1APID:    s1ap.Ptr(hoReq.MMEUES1APID),
				ENBUES1APID:    s1ap.Ptr(s1ap.ENBUES1APID(55)),
				ERABAdmitted:   []s1ap.ERABAdmittedItem{item},
				TargetToSource: s1ap.TransparentContainer{0xaa},
			}

			handleHandoverRequestAcknowledge(context.Background(), m, mme.NewRadioForTest(target), successfulValue(t, mustMarshal(t, ack.Marshal)))

			out, _ := lastPDU(t, source).(*s1ap.SuccessfulOutcome)

			cmd, err := s1ap.ParseHandoverCommand(out.Value)
			if err != nil {
				t.Fatalf("parse HANDOVER COMMAND: %v", err)
			}

			if len(cmd.ERABSubjecttoDataForwarding) != 0 {
				t.Errorf("relayed %d forwarding items built from an incomplete tunnel address pair, want none: %+v",
					len(cmd.ERABSubjecttoDataForwarding), cmd.ERABSubjecttoDataForwarding)
			}
		})
	}
}

func TestHandoverDropsOnlyTheUnusableForwardingDirection(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	required := sampleHandoverRequired(ue)
	required.DirectForwardingPathAvailability = s1ap.Ptr(s1ap.DirectForwardingPathAvailable)

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, required.Marshal)))

	req, _ := lastPDU(t, target).(*s1ap.InitiatingMessage)

	hoReq, err := s1ap.ParseHandoverRequest(req.Value)
	if err != nil {
		t.Fatalf("parse HANDOVER REQUEST: %v", err)
	}

	ack := &s1ap.HandoverRequestAcknowledge{
		MMEUES1APID: s1ap.Ptr(hoReq.MMEUES1APID),
		ENBUES1APID: s1ap.Ptr(s1ap.ENBUES1APID(55)),
		ERABAdmitted: []s1ap.ERABAdmittedItem{{
			ERABID:                s1ap.ERABID(mme.DefaultERABID),
			TransportLayerAddress: ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 2}),
			GTPTEID:               0x99,
			DLTransportLayerAddr:  s1ap.Ptr(ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 3, 7})),
			DLGTPTEID:             s1ap.Ptr(s1ap.GTPTEID(0xfeed)),
			ULTransportLayerAddr:  s1ap.Ptr(ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 4})),
			ULGTPTEID:             s1ap.Ptr(s1ap.GTPTEID(0xbeef)),
		}},
		TargetToSource: s1ap.TransparentContainer{0xaa},
	}

	handleHandoverRequestAcknowledge(context.Background(), m, mme.NewRadioForTest(target), successfulValue(t, mustMarshal(t, ack.Marshal)))

	out, _ := lastPDU(t, source).(*s1ap.SuccessfulOutcome)

	cmd, err := s1ap.ParseHandoverCommand(out.Value)
	if err != nil {
		t.Fatalf("parse HANDOVER COMMAND: %v", err)
	}

	if len(cmd.ERABSubjecttoDataForwarding) != 1 {
		t.Fatalf("E-RABSubjecttoDataForwardingList has %d items, want 1", len(cmd.ERABSubjecttoDataForwarding))
	}

	item := cmd.ERABSubjecttoDataForwarding[0]

	if item.DLTransportLayerAddr != nil || item.DLGTPTEID != nil {
		t.Errorf("relayed a DL forwarding endpoint the source eNB cannot reach: addr %v teid %v: TS 36.413 §8.4.1.2 has the source eNB read the pair's presence as downlink forwarding being possible",
			item.DLTransportLayerAddr, item.DLGTPTEID)
	}

	if got := item.ULTransportLayerAddr; got == nil || *got != ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 4}) {
		t.Errorf("forwarded UL transport layer address = %v, want 10.4.0.4", got)
	}

	if item.ULGTPTEID == nil || *item.ULGTPTEID != 0xbeef {
		t.Errorf("forwarded UL GTP-TEID = %v, want 0xbeef", item.ULGTPTEID)
	}
}

func TestHandoverNotifySchedulesForwardingRelease(t *testing.T) {
	x := handoverForwardingExchangeFull(t, false)

	notify := &s1ap.HandoverNotify{
		MMEUES1APID: x.hoReq.MMEUES1APID,
		ENBUES1APID: s1ap.ENBUES1APID(55),
		EUTRANCGI:   s1ap.Ptr(s1ap.EUTRANCGI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, CellID: 1}),
		TAI:         s1ap.Ptr(s1ap.TAI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: 1}),
	}

	handleHandoverNotify(context.Background(), x.m, mme.NewRadioForTest(x.target), initiatingValue(t, mustMarshal(t, notify.Marshal)))

	if !x.ue.ForwardingReleaseArmedForTest() {
		t.Error("a completed handover did not start the MME's indirect forwarding release timer (TS 23.401 §5.5.1.2 step 14)")
	}

	if len(x.sessions.forwardingClosed) != 0 {
		t.Error("a completed handover released its forwarding tunnel immediately")
	}
}

func TestHandoverFailureReleasesForwardingTunnel(t *testing.T) {
	x := handoverForwardingExchangeFull(t, false)

	fail := &s1ap.HandoverFailure{
		MMEUES1APID: s1ap.Ptr(x.hoReq.MMEUES1APID),
		Cause:       s1ap.Ptr(s1ap.CauseRadioNetworkNoRadioResourcesInTargetCell.Cause()),
	}

	handleHandoverFailure(context.Background(), x.m, mme.NewRadioForTest(x.target), unsuccessfulValue(t, mustMarshal(t, fail.Marshal)))

	if len(x.sessions.forwardingClosed) == 0 {
		t.Error("a refused handover left its forwarding tunnel behind")
	}
}

func TestHandoverAbandonedReleasesForwardingTunnel(t *testing.T) {
	x := handoverForwardingExchangeFull(t, false)

	x.m.FireHandoverGuardForTest(x.ue)

	if len(x.sessions.forwardingClosed) == 0 {
		t.Error("an abandoned handover left its forwarding tunnel behind")
	}
}

func TestHandoverCancelAfterCompletionKeepsForwardingTunnel(t *testing.T) {
	x := handoverForwardingExchangeFull(t, false)

	notify := &s1ap.HandoverNotify{
		MMEUES1APID: x.hoReq.MMEUES1APID,
		ENBUES1APID: s1ap.ENBUES1APID(55),
		EUTRANCGI:   s1ap.Ptr(s1ap.EUTRANCGI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, CellID: 1}),
		TAI:         s1ap.Ptr(s1ap.TAI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: 1}),
	}

	handleHandoverNotify(context.Background(), x.m, mme.NewRadioForTest(x.target), initiatingValue(t, mustMarshal(t, notify.Marshal)))

	cancel := &s1ap.HandoverCancel{
		MMEUES1APID: x.hoReq.MMEUES1APID,
		ENBUES1APID: s1ap.ENBUES1APID(55),
		Cause:       s1ap.Ptr(s1ap.CauseRadioNetworkNoRadioResourcesInTargetCell.Cause()),
	}

	handleHandoverCancel(context.Background(), x.m, mme.NewRadioForTest(x.source), initiatingValue(t, mustMarshal(t, cancel.Marshal)))

	if len(x.sessions.forwardingClosed) != 0 {
		t.Error("a cancel arriving after the handover completed tore down the forwarding tunnel the timer still owns")
	}
}

func TestHandoverForwardingEndpointIsDualStack(t *testing.T) {
	sessions := &fakeSessionManager{
		forwardingTEID: 0xABCD,
		forwardingIPv6: netip.MustParseAddr("2001:db8::1"),
	}

	m := newTestMMEWithSessions(t, sessions)
	ue, source, target := handoverUE(t, m)

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	req, ok := lastPDU(t, target).(*s1ap.InitiatingMessage)
	if !ok {
		t.Fatalf("expected HANDOVER REQUEST to target, got %T", lastPDU(t, target))
	}

	hoReq, err := s1ap.ParseHandoverRequest(req.Value)
	if err != nil {
		t.Fatalf("parse HANDOVER REQUEST: %v", err)
	}

	ack := &s1ap.HandoverRequestAcknowledge{
		MMEUES1APID: s1ap.Ptr(hoReq.MMEUES1APID),
		ENBUES1APID: s1ap.Ptr(s1ap.ENBUES1APID(55)),
		ERABAdmitted: []s1ap.ERABAdmittedItem{{
			ERABID:                s1ap.ERABID(mme.DefaultERABID),
			TransportLayerAddress: ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 2}),
			GTPTEID:               0x99,
			DLTransportLayerAddr:  s1ap.Ptr(ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 3})),
			DLGTPTEID:             s1ap.Ptr(s1ap.GTPTEID(0xfeed)),
		}},
		TargetToSource: s1ap.TransparentContainer{0xaa},
	}

	handleHandoverRequestAcknowledge(context.Background(), m, mme.NewRadioForTest(target), successfulValue(t, mustMarshal(t, ack.Marshal)))

	out, ok := lastPDU(t, source).(*s1ap.SuccessfulOutcome)
	if !ok {
		t.Fatalf("expected HANDOVER COMMAND to source, got %T", lastPDU(t, source))
	}

	cmd, err := s1ap.ParseHandoverCommand(out.Value)
	if err != nil {
		t.Fatalf("parse HANDOVER COMMAND: %v", err)
	}

	if len(cmd.ERABSubjecttoDataForwarding) != 1 {
		t.Fatalf("E-RABSubjecttoDataForwardingList has %d items, want 1", len(cmd.ERABSubjecttoDataForwarding))
	}

	if got := cmd.ERABSubjecttoDataForwarding[0].DLTransportLayerAddr; got == nil || got.Bits() != 160 {
		t.Fatalf("forwarding transport layer address is %v, want the 160-bit dual-stack form", got)
	}
}

func TestHandoverTakesTargetCEModeBSupport(t *testing.T) {
	m := newTestMME(t)
	ue, source, target := handoverUE(t, m)

	if ue.CEModeBRestricted() != nil {
		t.Fatal("CE mode B restriction set before any cell reported CE mode B support")
	}

	handleHandoverRequired(context.Background(), m, mme.NewRadioForTest(source), initiatingValue(t, mustMarshal(t, sampleHandoverRequired(ue).Marshal)))

	targetMME := targetMMEUEID(t, target)

	const targetENBUEID s1ap.ENBUES1APID = 55

	ack := &s1ap.HandoverRequestAcknowledge{
		MMEUES1APID: s1ap.Ptr(targetMME),
		ENBUES1APID: s1ap.Ptr(targetENBUEID),
		ERABAdmitted: []s1ap.ERABAdmittedItem{{
			ERABID:                s1ap.ERABID(mme.DefaultERABID),
			TransportLayerAddress: ap.TransportLayerAddressFromOctets([]byte{10, 4, 0, 2}),
			GTPTEID:               0x99,
		}},
		TargetToSource:          s1ap.TransparentContainer{0xaa},
		CEmodeBSupportIndicator: s1ap.Ptr(s1ap.CEmodeBSupportIndicatorSupported),
	}

	handleHandoverRequestAcknowledge(context.Background(), m, mme.NewRadioForTest(target), successfulValue(t, mustMarshal(t, ack.Marshal)))

	if ue.CEModeBRestricted() != nil {
		t.Fatal("target cell's CE mode B support applied before the handover completed")
	}

	notify := &s1ap.HandoverNotify{
		MMEUES1APID: targetMME,
		ENBUES1APID: targetENBUEID,
		EUTRANCGI:   s1ap.Ptr(s1ap.EUTRANCGI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, CellID: 1}),
		TAI:         s1ap.Ptr(s1ap.TAI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: 1}),
	}
	handleHandoverNotify(context.Background(), m, mme.NewRadioForTest(target), initiatingValue(t, mustMarshal(t, notify.Marshal)))

	if r := ue.CEModeBRestricted(); r == nil || *r != s1ap.CEModeBRestrictedNotRestricted {
		t.Fatalf("CE mode B restriction %v after a handover to a CE mode B cell, want not restricted", r)
	}
}
