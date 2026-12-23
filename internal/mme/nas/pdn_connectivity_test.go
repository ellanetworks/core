// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/mme"
	mmes1ap "github.com/ellanetworks/core/internal/mme/s1ap"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/per/ap"
	"github.com/ellanetworks/core/s1ap"
)

func findERABSetupRequest(t *testing.T, cc *captureConn) *s1ap.ERABSetupRequest {
	t.Helper()

	cc.mu.Lock()
	defer cc.mu.Unlock()

	for i := len(cc.sent) - 1; i >= 0; i-- {
		pdu, err := s1ap.Unmarshal(cc.sent[i])
		if err != nil {
			continue
		}

		im, ok := pdu.(*s1ap.InitiatingMessage)
		if !ok || im.ProcedureCode != s1ap.ProcERABSetup {
			continue
		}

		req, err := s1ap.ParseERABSetupRequest(im.Value)
		if err != nil {
			t.Fatalf("parse E-RAB Setup Request: %v", err)
		}

		return req
	}

	t.Fatal("no E-RAB Setup Request sent")

	return nil
}

func findERABReleaseCommand(t *testing.T, cc *captureConn) *s1ap.ERABReleaseCommand {
	t.Helper()

	cc.mu.Lock()
	defer cc.mu.Unlock()

	for i := len(cc.sent) - 1; i >= 0; i-- {
		pdu, err := s1ap.Unmarshal(cc.sent[i])
		if err != nil {
			continue
		}

		im, ok := pdu.(*s1ap.InitiatingMessage)
		if !ok || im.ProcedureCode != s1ap.ProcERABRelease {
			continue
		}

		cmd, err := s1ap.ParseERABReleaseCommand(im.Value)
		if err != nil {
			t.Fatalf("parse E-RAB Release Command: %v", err)
		}

		return cmd
	}

	t.Fatal("no E-RAB Release Command sent")

	return nil
}

func lastDownlinkESM(t *testing.T, ue *mme.UeContext, cc *captureConn) []byte {
	t.Helper()

	wire := decodeDownlinkNAS(t, cc.sent[len(cc.sent)-1])

	plain, err := unprotected(eps.Unprotect(wire, nas.MakeCount(0, wire[5]), nas.DirectionDownlink, mustSecurityContext(t, ue.EIA(), ue.EEA(), ue.KnasIntForTest(), ue.KnasEncForTest())))
	if err != nil {
		t.Fatalf("unprotect downlink: %v", err)
	}

	return plain
}

// TS 24.301 §6.5
func TestAdditionalPDNConnectionLifecycle(t *testing.T) {
	m := newTestMME(t)
	ue, cc := securedUE(t, m)

	p0 := testPDN(ue)
	p0.Apn = "internet"

	connReq := &eps.PDNConnectivityRequest{
		PTI: 2, RequestType: 1, PDNType: eps.PDNTypeIPv4, AccessPointName: new(eps.APN("ims")),
	}

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), connReq)

	p := ue.PdnForAPN("ims")
	if p == nil {
		t.Fatal("second PDN connection not created")
	}

	if p.Ebi != 6 {
		t.Fatalf("second PDN EBI = %d, want 6", p.Ebi)
	}

	req := findERABSetupRequest(t, cc)
	if len(req.ERABToBeSetup) != 1 || req.ERABToBeSetup[0].ERABID != 6 || len(req.ERABToBeSetup[0].NASPDU) == 0 {
		t.Fatalf("E-RAB Setup Request malformed: %+v", req)
	}

	tla, err := ap.TransportLayerAddressFrom(netip.MustParseAddr("10.31.0.9"))
	if err != nil {
		t.Fatal(err)
	}

	resp := &s1ap.ERABSetupResponse{
		MMEUES1APID: s1ap.Ptr(ue.Conn().MMEUES1APID), ENBUES1APID: s1ap.Ptr(ue.Conn().ENBUES1APID()),
		ERABSetup: []s1ap.ERABSetupItemBearerSURes{{
			ERABID: 6, TransportLayerAddress: tla, GTPTEID: 0x1234,
		}},
	}

	rb, err := resp.Marshal()
	if err != nil {
		t.Fatal(err)
	}

	rpdu, err := s1ap.Unmarshal(rb)
	if err != nil {
		t.Fatal(err)
	}

	mmes1ap.HandleERABSetupResponse(context.Background(), m, mme.NewRadioForTest(cc), rpdu.(*s1ap.SuccessfulOutcome).Value)

	if ue.Pdns[6].EnbFTEID.TEID != 0x1234 {
		t.Fatalf("eNB F-TEID not recorded on the second PDN: %+v", ue.Pdns[6].EnbFTEID)
	}

	if !m.Session.(*fakeSessionManager).modifiedENB.Addr.IsValid() {
		t.Fatal("ModifyEPSSession not called for the second PDN")
	}

	acc := &eps.ActivateDefaultEPSBearerContextAccept{EPSBearerIdentity: 6, PTI: 2}

	handleActivateDefaultBearerAccept(context.Background(), m, ue, acc)

	dis := &eps.PDNDisconnectRequest{PTI: 3, LinkedEPSBearerIdentity: 6}

	handlePDNDisconnectRequest(context.Background(), m, ue, ue.Conn(), dis)

	if !ue.Pdns[6].Deactivating || !ue.Pdns[6].Disconnecting {
		t.Fatalf("deactivation not in flight for the disconnected PDN: %+v", ue.Pdns[6])
	}

	if !m.Session.(*fakeSessionManager).released {
		t.Fatal("EPS session not released up front on the PDN disconnect request; the UPF would keep forwarding until the accept")
	}

	if causes := m.Session.(*fakeSessionManager).releaseCauses; len(causes) != 1 || causes[0].Reason != models.ReleaseUERequested {
		t.Fatalf("release causes = %+v, want one UE-requested release", causes)
	}

	relCmd := findERABReleaseCommand(t, cc)
	if len(relCmd.ERABToBeReleased) != 1 || relCmd.ERABToBeReleased[0].ERABID != 6 || len(relCmd.NASPDU) == 0 {
		t.Fatalf("E-RAB Release Command malformed: %+v", relCmd)
	}

	relResp := &s1ap.ERABReleaseResponse{
		MMEUES1APID: s1ap.Ptr(ue.Conn().MMEUES1APID), ENBUES1APID: s1ap.Ptr(ue.Conn().ENBUES1APID()),
		ERABReleased: []s1ap.ERABReleaseItemBearerRelComp{{ERABID: 6}},
	}

	rrb, err := relResp.Marshal()
	if err != nil {
		t.Fatal(err)
	}

	rrpdu, err := s1ap.Unmarshal(rrb)
	if err != nil {
		t.Fatal(err)
	}

	mmes1ap.HandleERABReleaseResponse(context.Background(), m, mme.NewRadioForTest(cc), rrpdu.(*s1ap.SuccessfulOutcome).Value)

	da := &eps.DeactivateEPSBearerContextAccept{EPSBearerIdentity: 6, PTI: 3}

	handleDeactivateBearerAccept(context.Background(), m, ue, da)

	if _, ok := ue.Pdns[6]; ok {
		t.Fatal("second PDN not released after disconnect accept")
	}

	if _, ok := m.LookupUe(ue.Conn().MMEUES1APID); !ok {
		t.Fatal("UE removed by a single-PDN disconnect; expected it to stay registered")
	}

	if ue.EMMState() != mme.EMMRegistered {
		t.Fatalf("UE emmState = %v after PDN disconnect, want mme.EMMRegistered", ue.EMMState())
	}

	if p := m.DefaultPDN(ue); p == nil || p.Apn != "internet" {
		t.Fatal("default PDN disturbed by the second PDN's disconnect")
	}
}

// TS 24.301 §6.4.1.6
func TestAdditionalPDNActivationIsGuarded(t *testing.T) {
	m := newTestMME(t)
	ue, _ := securedUE(t, m)

	testPDN(ue).Apn = "internet"

	connReq := &eps.PDNConnectivityRequest{
		PTI: 2, RequestType: 1, PDNType: eps.PDNTypeIPv4, AccessPointName: new(eps.APN("ims")),
	}

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), connReq)

	p := ue.PdnForAPN("ims")
	if p == nil {
		t.Fatal("second PDN connection not created")
	}

	if !m.ESMGuardActiveForTest(p) {
		t.Fatal("T3485 guard not armed on additional-PDN activation; a lost ACTIVATE DEFAULT would leak the PDN")
	}

	acc := &eps.ActivateDefaultEPSBearerContextAccept{EPSBearerIdentity: eps.EPSBearerIdentity(p.Ebi), PTI: 2}

	handleActivateDefaultBearerAccept(context.Background(), m, ue, acc)

	if m.ESMGuardActiveForTest(p) {
		t.Fatal("T3485 guard still armed after the UE accepted the default bearer; it would retransmit indefinitely")
	}
}

// TS 24.301 §6.4.1.6
func TestAdditionalPDNActivationTimeoutReleasesPDN(t *testing.T) {
	m := newTestMME(t)
	m.SetESMGuardConfigForTest(5*time.Millisecond, 2)

	ue, _ := securedUE(t, m)

	testPDN(ue).Apn = "internet"

	connReq := &eps.PDNConnectivityRequest{
		PTI: 2, RequestType: 1, PDNType: eps.PDNTypeIPv4, AccessPointName: new(eps.APN("ims")),
	}

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), connReq)

	if ue.PdnForAPN("ims") == nil {
		t.Fatal("second PDN connection not created")
	}

	deadline := time.Now().Add(2 * time.Second)
	for ue.PDNCount() > 1 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}

	if got := ue.PDNCount(); got != 1 {
		t.Fatalf("additional PDN not released after activation timed out: PDNCount = %d, want 1 (it leaked)", got)
	}
}

func TestConnectedSubscriberReportsAllPDNs(t *testing.T) {
	m := newTestMME(t)
	ue, _ := securedUE(t, m)

	def := testPDN(ue)
	def.Apn = "internet"
	def.PdnType = eps.PDNTypeIPv4
	def.UeIP = netip.MustParseAddr("10.45.0.2")

	second := ue.EnsurePDN(6)
	second.Apn = "ims"
	second.PdnType = eps.PDNTypeIPv4
	second.UeIP = netip.MustParseAddr("10.46.0.2")

	cs, ok := m.LookupSubscriber(ue.IMSI())
	if !ok {
		t.Fatal("subscriber not found")
	}

	if cs.NumSessions != 2 || len(cs.Sessions) != 2 {
		t.Fatalf("NumSessions = %d / len(Sessions) = %d, want 2", cs.NumSessions, len(cs.Sessions))
	}

	if cs.Sessions[0].BearerID != 5 || cs.Sessions[0].APN != "internet" ||
		cs.Sessions[1].BearerID != 6 || cs.Sessions[1].APN != "ims" {
		t.Fatalf("sessions not reported in EBI order: %+v", cs.Sessions)
	}
}

func TestAdditionalPDNRejectedUnknownAPN(t *testing.T) {
	m := newTestMME(t)
	ue, cc := securedUE(t, m)

	p0 := testPDN(ue)
	p0.Apn = "internet"

	connReq := &eps.PDNConnectivityRequest{
		PTI: 4, RequestType: 1, PDNType: eps.PDNTypeIPv4, AccessPointName: new(eps.APN("enterprise")),
	}

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), connReq)

	if ue.PdnForAPN("enterprise") != nil {
		t.Fatal("PDN created for an APN not in the profile")
	}

	reject, err := eps.ParsePDNConnectivityReject(lastDownlinkESM(t, ue, cc))
	if err != nil {
		t.Fatalf("expected a PDN Connectivity Reject: %v", err)
	}

	if reject.Cause != eps.ESMCauseMissingOrUnknownAPN {
		t.Fatalf("ESM cause = %d, want %d (unknown APN)", reject.Cause, eps.ESMCauseMissingOrUnknownAPN)
	}
}

// TS 24.301 §7.3
func TestPDNConnectivityRejectedInvalidHeader(t *testing.T) {
	cases := []struct {
		name      string
		req       *eps.PDNConnectivityRequest
		wantCause eps.ESMCause
	}{
		{"unassigned PTI", &eps.PDNConnectivityRequest{PTI: 0, RequestType: 1, PDNType: eps.PDNTypeIPv4, AccessPointName: new(eps.APN("ims"))}, eps.ESMCauseInvalidPTIValue},
		{"reserved PTI", &eps.PDNConnectivityRequest{PTI: 255, RequestType: 1, PDNType: eps.PDNTypeIPv4, AccessPointName: new(eps.APN("ims"))}, eps.ESMCauseInvalidPTIValue},
		{"assigned header EBI", &eps.PDNConnectivityRequest{EPSBearerIdentity: 5, PTI: 2, RequestType: 1, PDNType: eps.PDNTypeIPv4, AccessPointName: new(eps.APN("ims"))}, eps.ESMCauseInvalidEPSBearerIdentity},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestMME(t)
			ue, cc := securedUE(t, m)
			testPDN(ue).Apn = "internet"

			handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), tc.req)

			if ue.PdnForAPN("ims") != nil {
				t.Fatal("PDN created despite an invalid ESM header")
			}

			reject, err := eps.ParsePDNConnectivityReject(lastDownlinkESM(t, ue, cc))
			if err != nil {
				t.Fatalf("expected a PDN Connectivity Reject: %v", err)
			}

			if reject.Cause != tc.wantCause {
				t.Fatalf("ESM cause = %d, want %d", reject.Cause, tc.wantCause)
			}
		})
	}
}

func TestPDNDisconnectRejectedInvalidHeader(t *testing.T) {
	cases := []struct {
		name      string
		req       *eps.PDNDisconnectRequest
		wantCause eps.ESMCause
	}{
		{"unassigned PTI", &eps.PDNDisconnectRequest{PTI: 0, LinkedEPSBearerIdentity: 5}, eps.ESMCauseInvalidPTIValue},
		{"assigned header EBI", &eps.PDNDisconnectRequest{EPSBearerIdentity: 5, PTI: 3, LinkedEPSBearerIdentity: 5}, eps.ESMCauseInvalidEPSBearerIdentity},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestMME(t)
			ue, cc := securedUE(t, m)
			testPDN(ue).Apn = "internet"

			handlePDNDisconnectRequest(context.Background(), m, ue, ue.Conn(), tc.req)

			reject, err := eps.ParsePDNDisconnectReject(lastDownlinkESM(t, ue, cc))
			if err != nil {
				t.Fatalf("expected a PDN Disconnect Reject: %v", err)
			}

			if reject.Cause != tc.wantCause {
				t.Fatalf("ESM cause = %d, want %d", reject.Cause, tc.wantCause)
			}
		})
	}
}

func TestLastPDNDisconnectRejected(t *testing.T) {
	m := newTestMME(t)
	ue, cc := securedUE(t, m)

	p0 := testPDN(ue)
	p0.Apn = "internet"

	dis := &eps.PDNDisconnectRequest{PTI: 5, LinkedEPSBearerIdentity: eps.EPSBearerIdentity(mme.DefaultERABID)}

	handlePDNDisconnectRequest(context.Background(), m, ue, ue.Conn(), dis)

	if m.DefaultPDN(ue) == nil {
		t.Fatal("the only PDN was disconnected; expected it to be retained")
	}

	reject, err := eps.ParsePDNDisconnectReject(lastDownlinkESM(t, ue, cc))
	if err != nil {
		t.Fatalf("expected a PDN Disconnect Reject: %v", err)
	}

	if reject.Cause != eps.ESMCauseLastPDNDisconnectionNotAllow {
		t.Fatalf("ESM cause = %d, want %d (last PDN disconnect not allowed)", reject.Cause, eps.ESMCauseLastPDNDisconnectionNotAllow)
	}
}

func TestStandalonePDNConnectivityDefersToESMInformation(t *testing.T) {
	m := newTestMME(t)
	ue, cc := securedUE(t, m)

	testPDN(ue).Apn = "internet"

	eit := true
	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), &eps.PDNConnectivityRequest{
		PTI: 2, RequestType: 1, PDNType: eps.PDNTypeIPv4, ESMInformationTransferFlag: &eit,
	})

	wait := ue.Conn().PendingESMInfo()
	if wait == nil {
		t.Fatal("the ESM information transfer flag did not defer the request")
	}

	if wait.Standalone == nil || wait.Standalone.PTI != 2 {
		t.Fatalf("deferral is not recorded as the standalone request on PTI 2: %+v", wait.Standalone)
	}

	if ue.PdnForAPN("ims") != nil {
		t.Error("a PDN connection was opened before the deferred APN arrived")
	}

	if len(cc.sent) != 1 {
		t.Fatalf("downlink count is %d, want 1 (the ESM Information Request)", len(cc.sent))
	}

	apn := eps.APN("ims")
	handleESMInformationResponse(context.Background(), m, ue, ue.Conn(), &eps.ESMInformationResponse{
		PTI: 2, AccessPointName: &apn,
	})

	if ue.PdnForAPN("ims") == nil {
		t.Fatal("the resumed request did not open the PDN connection for the deferred APN")
	}
}

func TestStandalonePDNConnectivityRejectsWhenESMInformationNeverArrives(t *testing.T) {
	m := newTestMME(t)
	m.SetT3489ConfigForTest(5*time.Millisecond, 1)

	ue, cc := securedUE(t, m)

	testPDN(ue).Apn = "internet"

	eit := true
	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), &eps.PDNConnectivityRequest{
		PTI: 2, RequestType: 1, PDNType: eps.PDNTypeIPv4, ESMInformationTransferFlag: &eit,
	})

	waitFor(t, "T3489 to exhaust its retransmissions", func() bool { return cc.count() >= 3 })

	rej, err := eps.ParsePDNConnectivityReject(decodeProtectedDownlink(t, ue, cc.sent[2]))
	if err != nil {
		t.Fatalf("not a PDN Connectivity Reject: %v", err)
	}

	if rej.Cause != eps.ESMCauseESMInformationNotReceived {
		t.Errorf("ESM cause = %d, want %d", rej.Cause, eps.ESMCauseESMInformationNotReceived)
	}

	if rej.PTI != 2 {
		t.Errorf("PDN Connectivity Reject PTI = %d, want 2", rej.PTI)
	}

	if !ue.Connected() {
		t.Error("the UE was released; a failed standalone PDN connectivity leaves it connected")
	}
}

func TestPDNConnectivityWithoutAnAPNUsesTheDefaultAPN(t *testing.T) {
	m := newTestMME(t)
	ue, _ := securedUE(t, m)

	testPDN(ue).Apn = "ims"

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), &eps.PDNConnectivityRequest{
		PTI: 2, RequestType: 1, PDNType: eps.PDNTypeIPv4,
	})

	defer ue.Conn().StopNASGuard(t.Context())

	if got := m.Session.(*fakeSessionManager).lastRequest.APN; got != "internet" {
		t.Fatalf("PDN connection opened on APN %q, want the default %q", got, "internet")
	}
}

func TestModifyRejectWithInvalidEPSBearerIdentityDeactivatesTheBearer(t *testing.T) {
	m := newTestMME(t)
	ue, _ := connectedBearerUE(t, m)

	ims := ue.EnsurePDN(6)
	ims.Apn = "ims"
	ims.SessionRef = "ref-ims"
	ims.Modifying = &models.EPSBearerModification{APNAMBR: &models.Ambr{Uplink: models.MustParseBitRate("1 Mbps"), Downlink: models.MustParseBitRate("1 Mbps")}}

	handleModifyBearerReject(context.Background(), m, ue, ue.Conn(), &eps.ModifyEPSBearerContextReject{
		EPSBearerIdentity: 6,
		Cause:             eps.ESMCauseInvalidEPSBearerIdentity,
	})

	if m.LookupPDN(ue, 6) != nil {
		t.Fatal("the bearer the UE does not hold is still active")
	}

	want := []bearerModificationOutcome{{ref: "ref-ims", accepted: false}}
	if got := m.Session.(*fakeSessionManager).concluded; !slices.Equal(got, want) {
		t.Fatalf("SMF told %+v, want %+v", got, want)
	}
}

func TestAttachBearerRejectCauseNamesAnUnknownAPN(t *testing.T) {
	err := fmt.Errorf("no policy for APN %q: %w", "gone", models.ErrUnknownAPN)

	if got := attachBearerRejectCause(eps.RequestTypeInitialRequest, err); got != eps.ESMCauseMissingOrUnknownAPN {
		t.Fatalf("cause = %d, want #27", got)
	}
}

func openIMSPDN(t *testing.T, m *mme.MME, ue *mme.UeContext) *mme.PdnConnection {
	t.Helper()

	testPDN(ue).Apn = "internet"

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), imsConnectivityRequest(2))

	p := ue.PdnForAPN("ims")
	if p == nil {
		t.Fatal("second PDN connection not created")
	}

	return p
}

func imsConnectivityRequest(pti nas.ProcedureTransactionIdentity) *eps.PDNConnectivityRequest {
	return &eps.PDNConnectivityRequest{
		PTI: pti, RequestType: 1, PDNType: eps.PDNTypeIPv4, AccessPointName: new(eps.APN("ims")),
	}
}

func failERABSetup(t *testing.T, m *mme.MME, ue *mme.UeContext, cc *captureConn, ebi uint8) {
	t.Helper()

	resp := &s1ap.ERABSetupResponse{
		MMEUES1APID: s1ap.Ptr(ue.Conn().MMEUES1APID), ENBUES1APID: s1ap.Ptr(ue.Conn().ENBUES1APID()),
		ERABFailedToSetup: []s1ap.ERABItem{{
			ERABID: s1ap.ERABID(ebi),
			Cause:  s1ap.CauseRadioNetworkRadioResourcesNotAvailable.Cause(),
		}},
	}

	rb, err := resp.Marshal()
	if err != nil {
		t.Fatal(err)
	}

	rpdu, err := s1ap.Unmarshal(rb)
	if err != nil {
		t.Fatal(err)
	}

	mmes1ap.HandleERABSetupResponse(context.Background(), m, mme.NewRadioForTest(cc), rpdu.(*s1ap.SuccessfulOutcome).Value)
}

func sentERABRelease(t *testing.T, cc *captureConn) bool {
	t.Helper()

	cc.mu.Lock()
	defer cc.mu.Unlock()

	for _, b := range cc.sent {
		if pdu, err := s1ap.Unmarshal(b); err == nil {
			if im, ok := pdu.(*s1ap.InitiatingMessage); ok && im.ProcedureCode == s1ap.ProcERABRelease {
				return true
			}
		}
	}

	return false
}

func TestFailedDefaultBearerSetupRejectsThePDNConnectivityRequest(t *testing.T) {
	m := newTestMME(t)
	ue, cc := securedUE(t, m)

	p := openIMSPDN(t, m, ue)

	failERABSetup(t, m, ue, cc, p.Ebi)

	rej, err := eps.ParsePDNConnectivityReject(lastDownlinkESM(t, ue, cc))
	if err != nil {
		t.Fatalf("last downlink is not a PDN Connectivity Reject: %v", err)
	}

	if rej.PTI != 2 || rej.Cause != eps.ESMCauseServiceOptionTemporarilyOut {
		t.Fatalf("reject PTI %d cause %v, want PTI 2 and #34", rej.PTI, rej.Cause)
	}

	if sentERABRelease(t, cc) {
		t.Fatal("an E-RAB the eNB never set up was released, with a deactivation of a bearer the UE never activated")
	}

	if ue.PdnForAPN("ims") != nil {
		t.Fatal("the refused PDN connection was kept")
	}

	if m.ESMGuardActiveForTest(p) {
		t.Fatal("T3485 still armed for a PDN connection that was dropped")
	}

	if !m.Session.(*fakeSessionManager).released {
		t.Fatal("the anchor session of the refused PDN connection was not released")
	}

	if ue.PdnForAPN("internet") == nil || ue.EMMState() != mme.EMMRegistered {
		t.Fatal("the UE's other PDN connection or registration was disturbed")
	}
}

func TestFailedSetupOfAnActiveDefaultBearerStillDisconnectsIt(t *testing.T) {
	m := newTestMME(t)
	ue, cc := securedUE(t, m)

	p := openIMSPDN(t, m, ue)
	handleActivateDefaultBearerAccept(context.Background(), m, ue, &eps.ActivateDefaultEPSBearerContextAccept{EPSBearerIdentity: eps.EPSBearerIdentity(p.Ebi), PTI: 2})

	failERABSetup(t, m, ue, cc, p.Ebi)

	cmd := findERABReleaseCommand(t, cc)
	if _, err := eps.ParseDeactivateEPSBearerContextRequest(decodeDeactivate(t, ue, cmd)); err != nil {
		t.Fatalf("an active PDN connection that lost its E-RAB was not disconnected: %v", err)
	}
}

func decodeDeactivate(t *testing.T, ue *mme.UeContext, cmd *s1ap.ERABReleaseCommand) []byte {
	t.Helper()

	wire := []byte(cmd.NASPDU)
	if len(wire) == 0 {
		t.Fatal("E-RAB Release Command carries no NAS")
	}

	plain, err := unprotected(eps.Unprotect(wire, nas.MakeCount(0, wire[5]), nas.DirectionDownlink, mustSecurityContext(t, ue.EIA(), ue.EEA(), ue.KnasIntForTest(), ue.KnasEncForTest())))
	if err != nil {
		t.Fatalf("unprotect downlink: %v", err)
	}

	return plain
}

func TestRetransmittedPDNConnectivityRequestResendsTheActivation(t *testing.T) {
	m := newTestMME(t)
	ue, cc := securedUE(t, m)

	p := openIMSPDN(t, m, ue)
	setups := cc.count()

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), imsConnectivityRequest(2))

	act, err := eps.ParseActivateDefaultEPSBearerContextRequest(lastDownlinkESM(t, ue, cc))
	if err != nil {
		t.Fatalf("a retransmitted request was not answered with the Activate Default EPS Bearer Context Request: %v", err)
	}

	if uint8(act.EPSBearerIdentity) != p.Ebi || act.PTI != 2 {
		t.Fatalf("resent activation EBI %d PTI %d, want EBI %d PTI 2", act.EPSBearerIdentity, act.PTI, p.Ebi)
	}

	if cc.count() != setups+1 {
		t.Fatalf("sent %d messages for the retransmission, want only the resent activation", cc.count()-setups)
	}

	if ue.PdnForAPN("ims") != p || !m.ESMGuardActiveForTest(p) {
		t.Fatal("the pending activation was not continued under T3485")
	}
}

func TestDifferentPDNConnectivityRequestForAnActivatingAPNIsRejected(t *testing.T) {
	m := newTestMME(t)
	ue, cc := securedUE(t, m)

	p := openIMSPDN(t, m, ue)

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), imsConnectivityRequest(3))

	rej, err := eps.ParsePDNConnectivityReject(lastDownlinkESM(t, ue, cc))
	if err != nil || rej.PTI != 3 || rej.Cause != eps.ESMCauseMultiplePDNNotAllowed {
		t.Fatalf("reject %+v (%v), want PTI 3 with #55", rej, err)
	}

	if ue.PdnForAPN("ims") != p {
		t.Fatal("the pending activation was disturbed")
	}
}

func TestPDNConnectivityRequestForAnActiveAPNIsRejected(t *testing.T) {
	m := newTestMME(t)
	ue, cc := securedUE(t, m)

	p := openIMSPDN(t, m, ue)
	handleActivateDefaultBearerAccept(context.Background(), m, ue, &eps.ActivateDefaultEPSBearerContextAccept{EPSBearerIdentity: eps.EPSBearerIdentity(p.Ebi), PTI: 2})

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), imsConnectivityRequest(2))

	rej, err := eps.ParsePDNConnectivityReject(lastDownlinkESM(t, ue, cc))
	if err != nil || rej.Cause != eps.ESMCauseMultiplePDNNotAllowed {
		t.Fatalf("reject %+v (%v), want #55 once the activation was accepted", rej, err)
	}
}

func TestActivatingDefaultBearerIsNotModified(t *testing.T) {
	m := newTestMME(t)
	ue, _ := securedUE(t, m)
	ue.Conn().SetICS(mme.ICSCompleted)

	p := openIMSPDN(t, m, ue)

	err := m.ModifyEPSBearer(context.Background(), testSubscriber.IMSI, p.Ebi, models.EPSBearerModification{DNS: netip.MustParseAddr("10.9.9.9")})
	if !errors.Is(err, mme.ErrBearerBusy) {
		t.Fatalf("ModifyEPSBearer = %v, want %v while T3485 supervises the activation", err, mme.ErrBearerBusy)
	}
}

type fixedEmergency struct{}

func (fixedEmergency) EmergencyConfig(context.Context) (models.EmergencyConfig, bool, error) {
	return models.EmergencyConfig{DataNetwork: "sos", Snssai: models.Snssai{Sst: 1}}, true, nil
}

func TestEmergencyPDNConnectivityOpensTheEmergencyDataNetwork(t *testing.T) {
	m := newTestMME(t)
	m.Emergency = fixedEmergency{}
	ue, _ := securedUE(t, m)

	apn := eps.APN("internet")

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), &eps.PDNConnectivityRequest{
		PTI: 2, RequestType: eps.RequestTypeEmergency, PDNType: eps.PDNTypeIPv4, AccessPointName: &apn,
	})

	defer ue.Conn().StopNASGuard(t.Context())

	got := m.Session.(*fakeSessionManager).lastRequest
	if got.APN != "sos" || got.Snssai == nil || got.Snssai.Sst != 1 || got.RequestType != eps.RequestTypeEmergency || got.Subscription != nil {
		t.Fatalf("PDN request %+v, want an emergency request on sos", got)
	}
}

func TestEmergencyPDNConnectivityRefusedWithoutAnEmergencyDataNetwork(t *testing.T) {
	m := newTestMME(t)
	ue, _ := securedUE(t, m)

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), &eps.PDNConnectivityRequest{
		PTI: 2, RequestType: eps.RequestTypeEmergency, PDNType: eps.PDNTypeIPv4,
	})

	if got := m.Session.(*fakeSessionManager).lastRequest; got.APN != "" {
		t.Fatalf("PDN request %+v, want none", got)
	}
}

func TestEmergencyPDNConnectivityRefusedInNBS1Mode(t *testing.T) {
	m := newTestMME(t)
	m.Emergency = fixedEmergency{}
	ue, _ := securedUE(t, m)
	ue.SetNBIoTForTest(true)

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), &eps.PDNConnectivityRequest{
		PTI: 2, RequestType: eps.RequestTypeEmergency, PDNType: eps.PDNTypeIPv4,
	})

	if got := m.Session.(*fakeSessionManager).lastRequest; got.APN != "" {
		t.Fatalf("PDN request %+v, want none: emergency bearer services are not available in NB-S1 mode (TS 23.401 §4.3.12.1)", got)
	}
}

func TestNetworkFeatureSupportAdvertisesEmergencyBearerServices(t *testing.T) {
	m := newTestMME(t)
	ue, _ := securedUE(t, m)

	if nfs := m.NetworkFeatureSupport(eps.UENetworkCapability{}, mme.CIoT{}, true, m.DecideEmergencySupport(context.Background(), ue)); nfs.EMCBS {
		t.Fatal("EMC BS advertised without an emergency data network")
	}

	m.Emergency = fixedEmergency{}

	if nfs := m.NetworkFeatureSupport(eps.UENetworkCapability{}, mme.CIoT{}, true, m.DecideEmergencySupport(context.Background(), ue)); !nfs.EMCBS {
		t.Fatal("EMC BS not advertised with an emergency data network")
	}

	m.Emergency = failingEmergency{}

	if !m.DecideEmergencySupport(context.Background(), ue) {
		t.Fatal("EMC BS withdrawn on a database error")
	}
}

type failingEmergency struct{}

func (failingEmergency) EmergencyConfig(context.Context) (models.EmergencyConfig, bool, error) {
	return models.EmergencyConfig{}, false, errors.New("database unavailable")
}

func openEmergencyPDN(t *testing.T, m *mme.MME, ue *mme.UeContext) *mme.PdnConnection {
	t.Helper()

	m.Emergency = fixedEmergency{}
	testPDN(ue).Apn = "internet"

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), &eps.PDNConnectivityRequest{
		PTI: 2, RequestType: eps.RequestTypeEmergency, PDNType: eps.PDNTypeIPv4,
	})

	p := ue.PdnForAPN("sos")
	if p == nil || !p.Emergency {
		t.Fatalf("emergency PDN connection %+v, want one marked as emergency", p)
	}

	return p
}

func TestEmergencyPDNRetransmissionIsAlwaysResent(t *testing.T) {
	m := newTestMME(t)
	ue, cc := securedUE(t, m)

	p := openEmergencyPDN(t, m, ue)
	defer ue.Conn().StopNASGuard(t.Context())

	handlePDNConnectivityRequest(context.Background(), m, ue, ue.Conn(), &eps.PDNConnectivityRequest{
		PTI: 3, RequestType: eps.RequestTypeEmergency, PDNType: eps.PDNTypeIPv4v6,
	})

	act, err := eps.ParseActivateDefaultEPSBearerContextRequest(lastDownlinkESM(t, ue, cc))
	if err != nil || uint8(act.EPSBearerIdentity) != p.Ebi {
		t.Fatalf("activation %+v (%v), want the pending emergency activation resent", act, err)
	}
}

func TestEmergencyBearerModificationRejectedByTheGateway(t *testing.T) {
	m := newTestMME(t)
	ue, cc := securedUE(t, m)

	p := openEmergencyPDN(t, m, ue)
	defer ue.Conn().StopNASGuard(t.Context())

	handleBearerResourceModificationRequest(context.Background(), ue, ue.Conn(), &eps.BearerResourceModificationRequest{
		PTI: 4, EPSBearerIdentityForPacketFilter: eps.EPSBearerIdentity(p.Ebi),
	})

	rej, err := eps.ParseBearerResourceModificationReject(lastDownlinkESM(t, ue, cc))
	if err != nil || rej.Cause != eps.ESMCauseRequestRejectedByServingGW {
		t.Fatalf("reject %+v (%v), want #30", rej, err)
	}
}
