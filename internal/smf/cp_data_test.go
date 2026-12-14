// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package smf_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/smf"
	"github.com/ellanetworks/core/nas/fgs"
)

var testCPPacket = []byte{0x45, 0x00, 0x00, 0x14, 0x00, 0x00}

func controlPlaneEPSSession(t *testing.T) (*smf.SMF, *fakeUPF, *fakeMME, string) {
	t.Helper()

	store, upf := epsTestSMF()
	s := newTestSMF(&fakePCF{policy: epsPolicy()}, store, upf, &fakeAMF{})

	mmeCb := &fakeMME{}
	s.SetMME(mmeCb)

	req := epsRequest(1)
	req.ControlPlaneOnly = true

	bearer, err := s.CreateEPSSession(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	return s, upf, mmeCb, bearer.Ref
}

func lastFARs(upf *fakeUPF) []models.FAR {
	upf.mu.Lock()
	defer upf.mu.Unlock()

	if len(upf.modifyCalls) == 0 {
		return nil
	}

	return upf.modifyCalls[len(upf.modifyCalls)-1].UpdateFARs
}

func forwardsToControlPlane(fars []models.FAR) bool {
	for _, far := range fars {
		if far.ApplyAction.Forw && far.ForwardingParameters != nil && far.ForwardingParameters.DestinationInterface == models.InterfaceCPFunction {
			return true
		}
	}

	return false
}

func TestBindControlPlaneForwardsDownlinkToTheControlPlane(t *testing.T) {
	s, upf, _, ref := controlPlaneEPSSession(t)

	if err := s.BindControlPlane(context.Background(), ref); err != nil {
		t.Fatalf("BindControlPlane = %v", err)
	}

	if fars := lastFARs(upf); !forwardsToControlPlane(fars) {
		t.Fatalf("FARs = %+v, want downlink forwarded to the CP function", fars)
	}
}

func TestBindControlPlaneAfterDeactivationResumesForwarding(t *testing.T) {
	s, upf, _, ref := controlPlaneEPSSession(t)

	if err := s.BindControlPlane(context.Background(), ref); err != nil {
		t.Fatal(err)
	}

	if err := s.DeactivateEPSSession(context.Background(), ref); err != nil {
		t.Fatalf("DeactivateEPSSession = %v", err)
	}

	if forwardsToControlPlane(lastFARs(upf)) {
		t.Fatal("an idle session still forwards downlink to the CP function")
	}

	if err := s.BindControlPlane(context.Background(), ref); err != nil {
		t.Fatal(err)
	}

	if fars := lastFARs(upf); !forwardsToControlPlane(fars) {
		t.Fatalf("FARs = %+v, want forwarding to the CP function resumed", fars)
	}
}

func TestBindControlPlaneRefusesUserPlaneSession(t *testing.T) {
	store, upf := epsTestSMF()
	s := newTestSMF(&fakePCF{policy: epsPolicy()}, store, upf, &fakeAMF{})
	s.SetMME(&fakeMME{})

	bearer, err := s.CreateEPSSession(context.Background(), epsRequest(1))
	if err != nil {
		t.Fatal(err)
	}

	if err := s.BindControlPlane(context.Background(), bearer.Ref); err == nil {
		t.Fatal("BindControlPlane accepted a session without control plane only indication")
	}
}

func TestSendUplinkDataRefusesUserPlaneSession(t *testing.T) {
	store, upf := epsTestSMF()
	s := newTestSMF(&fakePCF{policy: epsPolicy()}, store, upf, &fakeAMF{})
	s.SetMME(&fakeMME{})

	bearer, err := s.CreateEPSSession(context.Background(), epsRequest(1))
	if err != nil {
		t.Fatal(err)
	}

	if bearer.ControlPlaneOnly || s.SessionControlPlaneOnly(bearer.Ref) {
		t.Fatal("a session without control plane only indication is reported as control plane only")
	}

	if err := s.SendUplinkData(context.Background(), bearer.Ref, testCPPacket); err == nil {
		t.Fatal("SendUplinkData accepted a session without control plane only indication")
	}
}

func TestControlPlaneOnlyIndicationTravelsWithTheSession(t *testing.T) {
	store, upf := epsTestSMF()
	s := newTestSMF(&fakePCF{policy: epsPolicy()}, store, upf, &fakeAMF{})
	s.SetMME(&fakeMME{})

	req := epsRequest(1)
	req.ControlPlaneOnly = true

	bearer, err := s.CreateEPSSession(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	if !bearer.ControlPlaneOnly || !s.SessionControlPlaneOnly(bearer.Ref) {
		t.Fatal("a control plane only session lost its indication")
	}
}

func TestSendUplinkDataInjectsOnTheSessionTunnel(t *testing.T) {
	s, upf, _, ref := controlPlaneEPSSession(t)

	if err := s.SendUplinkData(context.Background(), ref, testCPPacket); err != nil {
		t.Fatalf("SendUplinkData = %v", err)
	}

	upf.mu.Lock()
	defer upf.mu.Unlock()

	if len(upf.injected) != 1 {
		t.Fatalf("injected = %d packets, want 1", len(upf.injected))
	}

	got := upf.injected[0]
	if got.teid != 0xABCD || !got.s1u || !bytes.Equal(got.packet, testCPPacket) {
		t.Fatalf("injected = %+v, want the packet on S1-U TEID 0xabcd", got)
	}
}

func TestSendUplinkDataUnknownSession(t *testing.T) {
	store, upf := epsTestSMF()
	s := newTestSMF(&fakePCF{policy: epsPolicy()}, store, upf, &fakeAMF{})

	if err := s.SendUplinkData(context.Background(), "missing", testCPPacket); err == nil {
		t.Fatal("SendUplinkData accepted an unknown session")
	}
}

func TestHandleControlPlaneDownlinkDeliversThroughTheMME(t *testing.T) {
	s, _, mmeCb, ref := controlPlaneEPSSession(t)

	sc := s.GetSession(ref)
	if sc == nil || sc.PFCPContext == nil {
		t.Fatal("session has no PFCP context")
	}

	s.HandleControlPlaneDownlink(context.Background(), sc.PFCPContext.SEID, testCPPacket)

	mmeCb.mu.Lock()
	defer mmeCb.mu.Unlock()

	if len(mmeCb.delivered) != 1 {
		t.Fatalf("delivered = %d packets, want 1", len(mmeCb.delivered))
	}

	got := mmeCb.delivered[0]
	if got.imsi != "001010000000001" || got.ebi != 5 || !bytes.Equal(got.packet, testCPPacket) {
		t.Fatalf("delivered = %+v, want the packet for EBI 5 of the subscriber", got)
	}
}

func TestControlPlaneOnlyEstablishmentIsNotAcceptedWhenTheBindFails(t *testing.T) {
	pcf, store, upf, amfCb, mmeCb := interworkingFakes()
	amfCb.controlPlaneOnly = true
	upf.modifyErr = errors.New("modify refused")

	s := newTestSMF(pcf, store, upf, amfCb)
	s.SetMME(mmeCb)

	if _, _, err := s.CreateSmContext(context.Background(), testSUPI(), 1, testDNN, testSnssai, fgs.RequestTypeInitialRequest, buildPDUSessionEstRequest(), 0, nil); err == nil {
		t.Fatal("CreateSmContext succeeded although the control plane binding failed")
	}

	if calls := amfCb.n1(); len(calls) != 0 {
		t.Fatalf("N1 transfers = %d, want no Establishment Accept for a session that could not be bound", len(calls))
	}
}
