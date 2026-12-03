// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package smf_test

import (
	"context"
	"testing"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/smf"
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

	second, reject, err := createSession(context.Background(), t, s, 2, fgs.RequestTypeInitialEmergencyRequest)
	if err != nil || reject != nil {
		t.Fatalf("second emergency session: reject %+v, err %v", reject, err)
	}

	if s.GetSession(first) != nil || s.GetSession(second) == nil || s.SessionCount() != 1 {
		t.Fatalf("sessions %q kept %t, %q kept %t, count %d; want only the new one", first, s.GetSession(first) != nil, second, s.GetSession(second) != nil, s.SessionCount())
	}

	amfCb.mu.Lock()
	defer amfCb.mu.Unlock()

	if len(amfCb.droppedCalls) != 1 || amfCb.droppedCalls[0].pduSessionID != 1 {
		t.Fatalf("AMF told %+v, want the old emergency session 1 released", amfCb.droppedCalls)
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
