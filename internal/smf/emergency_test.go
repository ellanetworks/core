// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package smf_test

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/smf"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/nas/fgs"
)

func TestEmergencySessionGetsTheFixedEmergencyPolicy(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	pcf.policy.Emergency = true
	pcf.policy.IMS = true
	s := newTestSMF(pcf, store, upf, amfCb)

	ref, reject, err := createSession(context.Background(), t, s, 1, fgs.RequestTypeInitialEmergencyRequest)
	if err != nil || reject != nil || ref == "" {
		t.Fatalf("emergency session: ref %q, reject %+v, err %v", ref, reject, err)
	}

	pcf.mu.Lock()
	c := pcf.associations[ref]
	pcf.mu.Unlock()

	want := smf.SubscribedQoS{Var5qi: 5, Arp: models.Arp{PriorityLevel: 1, PreemptCap: models.PreemptionCapabilityMayPreempt, PreemptVuln: models.PreemptionVulnerabilityNotPreemptable}}
	if !c.Emergency || !c.IMS || c.Subscribed.Var5qi != want.Var5qi || c.Subscribed.Arp != want.Arp ||
		c.Subscribed.SessionAMBR.Uplink.Bps() != 1_000_000 || c.Subscribed.SessionAMBR.Downlink.Bps() != 1_000_000 {
		t.Fatalf("policy context %+v, want an emergency IMS session at 5QI 5, ARP 1 and 1 Mbps", c)
	}
}

func TestEmergencyDataNetworkRefusesNormalSessions(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	pcf.policy.Emergency = true
	s := newTestSMF(pcf, store, upf, amfCb)

	_, reject, err := createSession(context.Background(), t, s, 1, fgs.RequestTypeInitialRequest)
	if err == nil || reject == nil {
		t.Fatalf("normal session on the emergency data network: reject %+v, err %v, want a reject", reject, err)
	}
}

func TestEmergencySessionNeedsTheEmergencyDataNetwork(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	s := newTestSMF(pcf, store, upf, amfCb)

	_, reject, err := createSession(context.Background(), t, s, 1, fgs.RequestTypeInitialEmergencyRequest)
	if err == nil || reject == nil {
		t.Fatalf("emergency session on a normal data network: reject %+v, err %v, want a reject", reject, err)
	}
}

func TestNewEmergencySessionReplacesTheExistingOne(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	pcf.policy.Emergency = true
	s := newTestSMF(pcf, store, upf, amfCb)

	first, reject, err := createSession(context.Background(), t, s, 1, fgs.RequestTypeInitialEmergencyRequest)
	if err != nil || reject != nil {
		t.Fatalf("first emergency session: reject %+v, err %v", reject, err)
	}

	n2, err := buildPDUSessionResourceSetupResponseTransfer(0x7001, net.ParseIP("10.3.0.9"))
	if err != nil {
		t.Fatalf("build N2 setup response: %v", err)
	}

	if err := s.UpdateSmContextN2InfoPduResSetupRsp(context.Background(), first, n2); err != nil {
		t.Fatalf("UpdateSmContextN2InfoPduResSetupRsp: %v", err)
	}

	second, reject, err := createSession(context.Background(), t, s, 2, fgs.RequestTypeInitialEmergencyRequest)
	if err != nil || reject != nil {
		t.Fatalf("second emergency session: reject %+v, err %v", reject, err)
	}

	if s.GetSession(first) != nil || s.GetSession(second) == nil || s.SessionCount() != 1 {
		t.Fatalf("sessions %q kept %t, %q kept %t, count %d; want only the new one", first, s.GetSession(first) != nil, second, s.GetSession(second) != nil, s.SessionCount())
	}

	amfCb.mu.Lock()
	defer amfCb.mu.Unlock()

	if len(amfCb.droppedCalls) == 0 || amfCb.droppedCalls[0].pduSessionID != 1 || len(amfCb.droppedCalls[0].n2Transfer) == 0 {
		t.Fatalf("AMF told %+v, want the old emergency session 1 released on the radio", amfCb.droppedCalls)
	}
}

func TestReconcileKeepsTheEmergencySession(t *testing.T) {
	pcf, store, upf, amfCb := defaultFakes()
	pcf.policy.Emergency = true
	s := newTestSMF(pcf, store, upf, amfCb)

	ref, reject, err := createSession(context.Background(), t, s, 1, fgs.RequestTypeInitialEmergencyRequest)
	if err != nil || reject != nil {
		t.Fatalf("emergency session: reject %+v, err %v", reject, err)
	}

	if err := s.ReconcileSession(context.Background(), ref); err != nil {
		t.Fatalf("ReconcileSession: %v", err)
	}

	if s.GetSession(ref) == nil {
		t.Fatal("reconcile released the emergency session, which has no subscriber policy by design")
	}
}

func TestReconcileReleasesSessionsWhoseKindNoLongerMatches(t *testing.T) {
	for _, tc := range []struct {
		name        string
		requestType eps.RequestType
		before      bool
	}{
		{"emergency session after emergency calls are turned off", eps.RequestTypeEmergency, true},
		{"normal session after emergency calls are turned on", eps.RequestTypeInitialRequest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcf, store, upf, amfCb, mmeCb := interworkingFakes()
			pcf.policy.Emergency = tc.before
			s := newTestSMF(pcf, store, upf, amfCb)
			s.SetMME(mmeCb)

			req := epsRequest(3)
			req.APN = testDNN
			req.Snssai = testSnssai
			req.RequestType = tc.requestType

			bearer, err := s.CreateEPSSession(context.Background(), req)
			if err != nil {
				t.Fatalf("CreateEPSSession: %v", err)
			}

			enb := models.FTEID{TEID: 0x6001, Addr: netip.MustParseAddr("192.168.40.10")}
			if err := s.ModifyEPSSession(context.Background(), bearer.Ref, epsTestEBI, enb, nil); err != nil {
				t.Fatalf("ModifyEPSSession: %v", err)
			}

			pcf.mu.Lock()
			pcf.policy.Emergency = !tc.before
			pcf.mu.Unlock()

			_ = s.ReconcileSession(context.Background(), bearer.Ref)

			mmeCb.mu.Lock()
			reactivations := len(mmeCb.reactivated)
			mmeCb.mu.Unlock()

			if reactivations == 0 && s.GetSession(bearer.Ref) != nil {
				t.Fatal("reconcile kept a session whose kind no longer matches its data network")
			}
		})
	}
}

func emergencyEPSSession(t *testing.T, inactivity time.Duration) (*smf.SMF, *fakeMME, string, *fakeStore) {
	t.Helper()

	pcf, store, upf, amfCb, mmeCb := interworkingFakes()
	pcf.policy.Emergency = true
	s := newTestSMF(pcf, store, upf, amfCb, smf.WithEmergencyInactivity(inactivity))
	s.SetMME(mmeCb)

	req := epsRequest(3)
	req.APN = testDNN
	req.Snssai = testSnssai
	req.RequestType = eps.RequestTypeEmergency

	bearer, err := s.CreateEPSSession(context.Background(), req)
	if err != nil {
		t.Fatalf("CreateEPSSession: %v", err)
	}

	enb := models.FTEID{TEID: 0x6001, Addr: netip.MustParseAddr("192.168.40.10")}
	if err := s.ModifyEPSSession(context.Background(), bearer.Ref, epsTestEBI, enb, nil); err != nil {
		t.Fatalf("ModifyEPSSession: %v", err)
	}

	return s, mmeCb, bearer.Ref, store
}

func reactivations(m *fakeMME) int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return len(m.reactivated)
}

func TestEmergencySessionReleasedAfterTheCallEnds(t *testing.T) {
	s, mmeCb, ref, _ := emergencyEPSSession(t, 20*time.Millisecond)

	pushRules(t, s, ref, voiceRule())
	pushRules(t, s, ref)

	deadline := time.Now().Add(2 * time.Second)
	for reactivations(mmeCb) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	if reactivations(mmeCb) == 0 {
		t.Fatal("the emergency session was kept after the inactivity timer expired")
	}
}

func TestEmergencyInactivityCancelledByANewCall(t *testing.T) {
	s, mmeCb, ref, _ := emergencyEPSSession(t, 50*time.Millisecond)

	pushRules(t, s, ref, voiceRule())
	pushRules(t, s, ref)
	pushRules(t, s, ref, voiceRule())

	time.Sleep(150 * time.Millisecond)

	if reactivations(mmeCb) != 0 {
		t.Fatal("the emergency session was released during a PSAP callback")
	}
}

func TestEmergencyInactivityNotStartedBeforeAnyCall(t *testing.T) {
	s, mmeCb, ref, _ := emergencyEPSSession(t, 20*time.Millisecond)

	pushRules(t, s, ref)

	time.Sleep(100 * time.Millisecond)

	if reactivations(mmeCb) != 0 {
		t.Fatal("the emergency session was released before any call")
	}
}

func TestEPSEmergencySessionReplacesThe5GOne(t *testing.T) {
	pcf, store, upf, amfCb, mmeCb := interworkingFakes()
	pcf.policy.Emergency = true
	s := newTestSMF(pcf, store, upf, amfCb)
	s.SetMME(mmeCb)

	first, reject, err := createSession(context.Background(), t, s, 1, fgs.RequestTypeInitialEmergencyRequest)
	if err != nil || reject != nil {
		t.Fatalf("5G emergency session: reject %+v, err %v", reject, err)
	}

	req := epsRequest(3)
	req.APN = testDNN
	req.Snssai = testSnssai
	req.RequestType = eps.RequestTypeEmergency

	if _, err := s.CreateEPSSession(context.Background(), req); err != nil {
		t.Fatalf("CreateEPSSession: %v", err)
	}

	if s.GetSession(first) != nil || s.SessionCount() != 1 {
		t.Fatalf("5G emergency session kept %t, count %d; want only the 4G one", s.GetSession(first) != nil, s.SessionCount())
	}
}

func TestDeletingTheEmergencyDataNetworkReleasesItsSessions(t *testing.T) {
	s, mmeCb, ref, store := emergencyEPSSession(t, time.Hour)

	store.mu.Lock()
	store.resolveErr = fmt.Errorf("get data network: %w", smf.ErrDNNNotFound)
	store.mu.Unlock()

	_ = s.ReconcileSession(context.Background(), ref)

	if reactivations(mmeCb) == 0 && s.GetSession(ref) != nil {
		t.Fatal("an emergency session was kept after its data network was deleted")
	}
}
