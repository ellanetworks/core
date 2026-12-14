// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1ap

import (
	"context"
	"fmt"
	"net/netip"
	"sync"
	"testing"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/mme/nas"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/sqn"
	"github.com/ellanetworks/core/internal/udm"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
	"github.com/ellanetworks/core/sctp"
)

var (
	testUEIP     = netip.AddrFrom4([4]byte{10, 45, 0, 2})
	testSGWFTEID = models.FTEID{TEID: 0x1234, Addr: netip.AddrFrom4([4]byte{10, 3, 0, 2})}
)

type captureConn struct {
	mu      sync.Mutex
	sent    [][]byte
	streams []uint16
}

func (c *captureConn) WriteMsg(b []byte, info *sctp.SndRcvInfo) (int, error) {
	c.mu.Lock()
	c.sent = append(c.sent, append([]byte(nil), b...))
	c.streams = append(c.streams, info.Stream)
	c.mu.Unlock()

	return len(b), nil
}

func (c *captureConn) WriteMsgWait(_ context.Context, b []byte, info *sctp.SndRcvInfo) (int, error) {
	return c.WriteMsg(b, info)
}

func (c *captureConn) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.sent)
}

func initialUEMessagePDU(t *testing.T, enbID s1ap.ENBUES1APID, nas []byte) []byte {
	t.Helper()

	plmn := s1ap.PLMNIdentity{0x00, 0xf1, 0x10}

	b, err := (&s1ap.InitialUEMessage{
		ENBUES1APID:           enbID,
		NASPDU:                s1ap.NASPDU(nas),
		TAI:                   s1ap.TAI{PLMNIdentity: plmn, TAC: 1},
		EUTRANCGI:             s1ap.Ptr(s1ap.EUTRANCGI{PLMNIdentity: plmn, CellID: 1}),
		RRCEstablishmentCause: s1ap.Ptr(s1ap.RRCCauseEmergency),
	}).Marshal()
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func initiatingValue(t *testing.T, b []byte) []byte {
	t.Helper()

	pdu, err := s1ap.Unmarshal(b)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	im, ok := pdu.(*s1ap.InitiatingMessage)
	if !ok {
		t.Fatalf("expected InitiatingMessage, got %T", pdu)
	}

	return im.Value
}

func parseUEContextReleaseCommand(t *testing.T, pdu []byte) *s1ap.UEContextReleaseCommand {
	t.Helper()

	msg, err := s1ap.Unmarshal(pdu)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	im, ok := msg.(*s1ap.InitiatingMessage)
	if !ok || im.ProcedureCode != s1ap.ProcUEContextRelease {
		t.Fatalf("expected UE Context Release Command, got %T", msg)
	}

	cmd, err := s1ap.ParseUEContextReleaseCommand(im.Value)
	if err != nil {
		t.Fatalf("parse command: %v", err)
	}

	return cmd
}

type fakeSessionManager struct {
	forwardingTEID    uint32
	forwardingIPv6    netip.Addr
	forwardingErr     error
	forwardingTargets []models.FTEID
	forwardingClosed  []string
	lastRequest       models.EPSBearerRequest
	modifiedENB       models.FTEID
	released          bool
	deactivated       bool
	modifyErr         map[uint8]error
	modifiedEBIs      []uint8
	releasedRefs      []string
	concluded         []bearerModificationOutcome
}

type bearerModificationOutcome struct {
	ref      string
	accepted bool
}

func (f *fakeSessionManager) failModify(ebi uint8, err error) {
	if f.modifyErr == nil {
		f.modifyErr = make(map[uint8]error)
	}

	f.modifyErr[ebi] = err
}

func (f *fakeSessionManager) TransferIdleToEPS(_ context.Context, _ etsi.SUPI, pduSessionID, _ uint8, _ string, snssai *models.Snssai) (models.EPSBearer, error) {
	return models.EPSBearer{
		Ref:          fmt.Sprintf("idle-ref-%d", pduSessionID),
		PDNType:      eps.PDNTypeIPv4,
		IPv4:         testUEIP,
		SGW:          testSGWFTEID,
		PDUSessionID: pduSessionID,
		Snssai:       snssai,
	}, nil
}

func (f *fakeSessionManager) UpdateAPNSubscription(context.Context, string, *models.APNSubscription) {
}

func (f *fakeSessionManager) CreateEPSSession(_ context.Context, req models.EPSBearerRequest) (models.EPSBearer, error) {
	f.lastRequest = req

	pdnType := req.RequestedPDNType
	if pdnType == 0 {
		pdnType = 1
	}

	bearer := models.EPSBearer{PDNType: eps.PDNType(pdnType), SGW: testSGWFTEID, ControlPlaneOnly: req.ControlPlaneOnly}
	if pdnType == 1 || pdnType == 3 {
		bearer.IPv4 = testUEIP
	}

	return bearer, nil
}

func (f *fakeSessionManager) ModifyEPSSession(_ context.Context, _ string, ebi uint8, enb models.FTEID, _ []models.DedicatedBearerEndpoint) error {
	if err, ok := f.modifyErr[ebi]; ok {
		return err
	}

	f.modifiedENB = enb
	f.modifiedEBIs = append(f.modifiedEBIs, ebi)

	return nil
}

func (f *fakeSessionManager) DeactivateEPSSession(_ context.Context, _ string) error {
	f.deactivated = true

	return nil
}

func (f *fakeSessionManager) HandleEPSPagingFailure(_ context.Context, _ string, _ uint8, _ models.EPSPagingFailureCause) error {
	return nil
}

func (f *fakeSessionManager) ClearEPSPagingSuppression(_ context.Context, _ string, _ uint8) error {
	return nil
}

func (f *fakeSessionManager) ReleaseEPSSession(_ context.Context, ref string, _ models.SessionReleaseRequest) error {
	f.released = true
	f.releasedRefs = append(f.releasedRefs, ref)

	return nil
}

func (f *fakeSessionManager) ReconcileSession(context.Context, string) error {
	return nil
}

func (f *fakeSessionManager) DedicatedBearerMoved(context.Context, string, uint32, models.FTEID) error {
	return nil
}

func (f *fakeSessionManager) DedicatedBearerActivated(context.Context, string, uint32, uint8, models.FTEID) error {
	return nil
}

func (f *fakeSessionManager) DedicatedBearerReleased(context.Context, string, uint32) {}

func (f *fakeSessionManager) DedicatedBearerModified(context.Context, string, uint32, models.BearerModificationOutcome) {
}

func (f *fakeSessionManager) DedicatedBearerWithoutFiveGSQoS(context.Context, string, uint32) {}

func (f *fakeSessionManager) CommitEPSBearerModification(_ context.Context, ref string, accepted bool) {
	f.concluded = append(f.concluded, bearerModificationOutcome{ref: ref, accepted: accepted})
}

type fakeBearerStore struct{}

func (fakeBearerStore) GetSubscriber(_ context.Context, imsi string) (*db.Subscriber, error) {
	return &db.Subscriber{Imsi: imsi, ProfileID: "test-profile"}, nil
}

func (f fakeBearerStore) GetSubscriberOrVisitor(ctx context.Context, imsi string) (*db.Subscriber, error) {
	return f.GetSubscriber(ctx, imsi)
}

func (fakeBearerStore) GetProfileByID(_ context.Context, id string) (*db.Profile, error) {
	return &db.Profile{ID: id, UeAmbrDownlink: "1 Gbps", UeAmbrUplink: "1 Gbps", Allow4G: true, Allow5G: true}, nil
}

func (fakeBearerStore) ListPoliciesByProfile(_ context.Context, _ string) ([]db.Policy, error) {
	return []db.Policy{
		{Var5qi: 9, Arp: 15, DataNetworkID: "test-dn", IsDefault: true, SessionAmbrUplink: "100 Mbps", SessionAmbrDownlink: "200 Mbps"},
		{Var5qi: 9, Arp: 15, DataNetworkID: "test-dn-ims"},
	}, nil
}

func (f fakeBearerStore) ListNetworkSlicesByIDs(ctx context.Context, ids []string) ([]db.NetworkSlice, error) {
	out := make([]db.NetworkSlice, 0, len(ids))

	for _, id := range ids {
		slice, err := f.GetNetworkSliceByID(ctx, id)
		if err != nil {
			return nil, err
		}

		out = append(out, *slice)
	}

	return out, nil
}

func (fakeBearerStore) GetDataNetworkByID(_ context.Context, id string) (*db.DataNetwork, error) {
	if id == "test-dn-ims" {
		return &db.DataNetwork{Name: "ims", IPv4Pool: "10.46.0.0/16"}, nil
	}

	return &db.DataNetwork{Name: "internet"}, nil
}

func (fakeBearerStore) GetNetworkSliceByID(_ context.Context, id string) (*db.NetworkSlice, error) {
	sd := "000001"
	return &db.NetworkSlice{ID: id, Sst: 1, Sd: &sd, Name: "test-slice"}, nil
}

func (fakeBearerStore) GetOperator(_ context.Context) (*db.Operator, error) {
	return &db.Operator{Mcc: "001", Mnc: "01", SupportedTACs: `["1"]`, Ciphering: `["AES"]`, Integrity: `["AES"]`, AmfRegionID: 1, AmfSetID: 1}, nil
}

func (fakeBearerStore) AMFPointer() int { return 1 }

var testSubscriber = struct {
	IMSI string
	K    [16]byte
	OPc  [16]byte
	SQN  [6]byte
}{
	IMSI: "001010000000001",
	K:    [16]byte{0x46, 0x5b, 0x5c, 0xe8, 0xb1, 0x99, 0xb4, 0x9f, 0xaa, 0x5f, 0x0a, 0x2e, 0xe2, 0x38, 0xa6, 0xbc},
	OPc:  [16]byte{0xcd, 0x63, 0xcb, 0x71, 0x95, 0x4a, 0x9f, 0x4e, 0x48, 0xa5, 0x99, 0x4e, 0x37, 0xa0, 0x2b, 0xaf},
	SQN:  [6]byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x01},
}

type fakeCredStore struct {
	mu   sync.Mutex
	subs map[string]*udm.Subscriber
}

func newFakeCredStore() *fakeCredStore {
	return &fakeCredStore{subs: map[string]*udm.Subscriber{
		testSubscriber.IMSI: {
			PermanentKey:   "465b5ce8b199b49faa5f0a2ee238a6bc",
			Opc:            "cd63cb71954a9f4e48a5994e37a02baf",
			SequenceNumber: "000000000001",
		},
	}}
}

func (f *fakeCredStore) GetSubscriber(_ context.Context, imsi string) (*udm.Subscriber, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	s, ok := f.subs[imsi]
	if !ok {
		return nil, fmt.Errorf("subscriber %s not found", imsi)
	}

	cp := *s

	return &cp, nil
}

func (f *fakeCredStore) UpdateSequenceNumber(_ context.Context, imsi, sqn string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if s, ok := f.subs[imsi]; ok {
		s.SequenceNumber = sqn
	}

	return nil
}

func noopKeyResolver(string, int) (string, error) { return "", nil }

func newTestMME(t *testing.T) *mme.MME {
	t.Helper()

	return newTestMMEWithSessions(t, &fakeSessionManager{})
}

func newTestMMEWithSessions(t *testing.T, sessions *fakeSessionManager) *mme.MME {
	t.Helper()

	m := mme.New(udm.New(newFakeCredStore(), noopKeyResolver), fakeBearerStore{}, sessions)
	m.NAS = &nasHandler{m: m}

	return m
}

type nasHandler struct{ m *mme.MME }

func (h *nasHandler) HandleNAS(ctx context.Context, conn *mme.UeConn, pdu []byte) {
	nas.HandleNAS(ctx, h.m, conn, pdu)
}

func (h *nasHandler) HandleServiceRequest(ctx context.Context, conn mme.S1APWriter, msg *s1ap.InitialUEMessage) {
	nas.HandleServiceRequest(ctx, h.m, conn, msg)
}

func securedUE(t *testing.T, m *mme.MME) (*mme.UeContext, *captureConn) {
	t.Helper()

	cc := &captureConn{}
	ue := m.NewUe(t.Context(), cc, 7)

	kasme := make([]byte, 32)
	for i := range kasme {
		kasme[i] = byte(i + 1)
	}

	if err := ue.SetSecurityContextForTest(kasme, 2, 2); err != nil {
		t.Fatal(err)
	}

	ue.Conn().MarkSecureExchangeEstablished()
	ue.ForceStateForTest(mme.EMMRegistered)
	ue.SetAccess(mme.Access{Allow4G: true, FiveGSInterworking: true})
	m.RegisterUEForTest(ue, testSubscriber.IMSI)

	return ue, cc
}

func testPDN(ue *mme.UeContext) *mme.PdnConnection {
	return ue.EnsurePDN(mme.DefaultERABID)
}

type hookSessionManager struct {
	*fakeSessionManager
	onModify func()
	fired    bool
}

func (h *hookSessionManager) ModifyEPSSession(ctx context.Context, imsi string, ebi uint8, enb models.FTEID, dedicated []models.DedicatedBearerEndpoint) error {
	if !h.fired && h.onModify != nil {
		h.fired = true
		h.onModify()
	}

	return h.fakeSessionManager.ModifyEPSSession(ctx, imsi, ebi, enb, dedicated)
}

func (f *fakeCredStore) AdvanceSequenceNumber(_ context.Context, imsi, resyncAuts, resyncRand string) (*udm.AdvancedCredentials, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	sub, ok := f.subs[imsi]
	if !ok {
		return nil, fmt.Errorf("subscriber %s not found", imsi)
	}

	next, err := sqn.Next(sub.SequenceNumber, sub.Opc, sub.PermanentKey, resyncAuts, resyncRand)
	if err != nil {
		return nil, err
	}

	sub.SequenceNumber = next

	return &udm.AdvancedCredentials{
		PermanentKey:   sub.PermanentKey,
		Opc:            sub.Opc,
		SequenceNumber: next,
	}, nil
}

func (f *fakeSessionManager) OpenEPSForwardingTunnel(_ context.Context, ref string, _ uint8, target models.FTEID) (models.ForwardingTunnel, error) {
	if f.forwardingErr != nil {
		return models.ForwardingTunnel{}, f.forwardingErr
	}

	f.forwardingTargets = append(f.forwardingTargets, target)

	return models.ForwardingTunnel{TEID: f.forwardingTEID, IPv4: netip.MustParseAddr("192.168.1.1"), IPv6: f.forwardingIPv6}, nil
}

func (f *fakeSessionManager) CloseEPSForwardingTunnel(_ context.Context, ref string) error {
	f.forwardingClosed = append(f.forwardingClosed, ref)

	return nil
}

func requirePDNDisconnected(t *testing.T, m *mme.MME, ue *mme.UeContext, ebi uint8) {
	t.Helper()

	if p := m.LookupPDN(ue, ebi); p != nil && !ue.BearerDeactivating(p) {
		t.Fatalf("PDN connection %d is neither released nor being disconnected (TS 23.401 §5.10.3)", ebi)
	}
}

func (*fakeSessionManager) BindControlPlane(context.Context, string) error { return nil }

func (*fakeSessionManager) SendUplinkData(context.Context, string, []byte) error { return nil }
