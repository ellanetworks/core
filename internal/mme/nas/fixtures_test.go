// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"context"
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/mme"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/sqn"
	"github.com/ellanetworks/core/internal/udm"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
)

var (
	testUEIP      = netip.AddrFrom4([4]byte{10, 45, 0, 2})
	testUEIPv6IID = [8]byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88}
	testSGWFTEID  = models.FTEID{TEID: 0x1234, Addr: netip.AddrFrom4([4]byte{10, 3, 0, 2})}
	testBearerQoS = models.EPSBearerQoS{QCI: 9, ARP: models.Arp{PriorityLevel: 15}, APNAMBR: models.Ambr{Uplink: models.MustParseBitRate("100 Mbps"), Downlink: models.MustParseBitRate("200 Mbps")}}
)

func connectedBearerUE(t *testing.T, m *mme.MME) (*mme.UeContext, *captureConn) {
	t.Helper()

	ue, cc := securedUE(t, m)
	p := testPDN(ue)
	p.Apn = "internet"
	p.SessionRef = "ref-internet"
	p.SessAmbrDLBps = testBearerQoS.APNAMBR.Downlink.Bps()
	p.SessAmbrULBps = testBearerQoS.APNAMBR.Uplink.Bps()
	p.Qci = testBearerQoS.QCI
	p.Arp = testBearerQoS.ARP

	return ue, cc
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

type fakeSessionManager struct {
	onUplink          func()
	forwardingTEID    uint32
	forwardingIPv6    netip.Addr
	forwardingErr     error
	forwardingTargets []models.FTEID
	forwardingClosed  []string
	lastRequest       models.EPSBearerRequest
	modifiedENB       models.FTEID
	released          bool
	releaseCauses     []models.SessionReleaseRequest
	deactivated       bool
	idleTransfers     []idleEPSTransfer
	idleTransferErr   error
	concluded         []bearerModificationOutcome
	boundControlPlane []string
	uplinkData        []uplinkPacket
}

type uplinkPacket struct {
	ref    string
	packet []byte
}

type bearerModificationOutcome struct {
	ref      string
	accepted bool
}

type idleEPSTransfer struct {
	Supi              etsi.SUPI
	PDUSessionID      uint8
	EPSBearerIdentity uint8
	Dnn               string
	Snssai            *models.Snssai
}

func (f *fakeSessionManager) TransferIdleToEPS(_ context.Context, supi etsi.SUPI, pduSessionID, epsBearerIdentity uint8, dnn string, snssai *models.Snssai) (models.EPSBearer, error) {
	f.idleTransfers = append(f.idleTransfers, idleEPSTransfer{
		Supi:              supi,
		PDUSessionID:      pduSessionID,
		EPSBearerIdentity: epsBearerIdentity,
		Dnn:               dnn,
		Snssai:            snssai,
	})

	if f.idleTransferErr != nil {
		return models.EPSBearer{}, f.idleTransferErr
	}

	if dnn != "internet" && dnn != "ims" {
		return models.EPSBearer{}, fmt.Errorf("no policy for APN %q", dnn)
	}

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

	bearer := models.EPSBearer{PDNType: eps.PDNType(pdnType), SGW: testSGWFTEID, QoS: testBearerQoS, ControlPlaneOnly: req.ControlPlaneOnly}
	if pdnType == 1 || pdnType == 3 {
		bearer.IPv4 = testUEIP
	}

	return bearer, nil
}

func (f *fakeSessionManager) ModifyEPSSession(_ context.Context, _ string, _ uint8, enb models.FTEID, _ []models.DedicatedBearerEndpoint) error {
	f.modifiedENB = enb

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

func (f *fakeSessionManager) ReleaseEPSSession(_ context.Context, _ string, cause models.SessionReleaseRequest) error {
	f.released = true
	f.releaseCauses = append(f.releaseCauses, cause)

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

type erroringSessionManager struct{ fakeSessionManager }

func (erroringSessionManager) CreateEPSSession(context.Context, models.EPSBearerRequest) (models.EPSBearer, error) {
	return models.EPSBearer{}, fmt.Errorf("no IP pool available for DNN")
}

type barredBearerStore struct{ fakeBearerStore }

func (barredBearerStore) GetProfileByID(_ context.Context, id string) (*db.Profile, error) {
	return &db.Profile{ID: id, UeAmbrDownlink: "1 Gbps", UeAmbrUplink: "1 Gbps", Allow4G: false, Allow5G: true}, nil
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
		{Var5qi: 9, Arp: 15, SliceID: "test-slice", DataNetworkID: "test-dn", IsDefault: true, SessionAmbrUplink: "100 Mbps", SessionAmbrDownlink: "200 Mbps"},
		{Var5qi: 9, Arp: 15, SliceID: "test-slice", DataNetworkID: "test-dn-ims", SessionAmbrUplink: "100 Mbps", SessionAmbrDownlink: "200 Mbps"},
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
		return nil, fmt.Errorf("subscriber %s: %w", imsi, udm.ErrSubscriberUnknown)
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

	m := mme.New(udm.New(newFakeCredStore(), noopKeyResolver), fakeBearerStore{}, &fakeSessionManager{})
	m.NAS = &nasHandler{m: m}

	return m
}

type countingBearerStore struct {
	fakeBearerStore
	reads atomic.Int64
}

func (s *countingBearerStore) GetOperator(ctx context.Context) (*db.Operator, error) {
	s.reads.Add(1)

	return s.fakeBearerStore.GetOperator(ctx)
}

func newCountingMME(t *testing.T) (*mme.MME, *countingBearerStore) {
	t.Helper()

	store := &countingBearerStore{}
	m := mme.New(udm.New(newFakeCredStore(), noopKeyResolver), store, &fakeSessionManager{})
	m.NAS = &nasHandler{m: m}

	return m, store
}

type nasHandler struct{ m *mme.MME }

func (h *nasHandler) HandleNAS(ctx context.Context, conn *mme.UeConn, pdu []byte) {
	HandleNAS(ctx, h.m, conn, pdu)
}

func (h *nasHandler) HandleServiceRequest(ctx context.Context, conn mme.S1APWriter, msg *s1ap.InitialUEMessage) {
	HandleServiceRequest(ctx, h.m, conn, msg)
}

var servedAttachTAI = s1ap.TAI{PLMNIdentity: s1ap.PLMNIdentity{0x00, 0xf1, 0x10}, TAC: 1}

func newAttachUe(m *mme.MME, conn mme.S1APWriter, enbUEID s1ap.ENBUES1APID) *mme.UeContext {
	ue := m.NewUe(context.Background(), conn, enbUEID)
	if ue != nil {
		ue.Conn().ServingTAI = servedAttachTAI
	}

	return ue
}

func securedUE(t *testing.T, m *mme.MME) (*mme.UeContext, *captureConn) {
	t.Helper()

	cc := &captureConn{}
	ue := newAttachUe(m, cc, 7)

	kasme := make([]byte, 32)
	for i := range kasme {
		kasme[i] = byte(i + 1)
	}

	if err := ue.SetSecurityContextForTest(kasme, 2, 2); err != nil {
		t.Fatal(err)
	}

	ue.Conn().MarkSecureExchangeEstablished()
	ue.ForceStateForTest(mme.EMMRegistered)
	m.RegisterUEForTest(ue, testSubscriber.IMSI)

	return ue, cc
}

func testPDN(ue *mme.UeContext) *mme.PdnConnection {
	return ue.EnsurePDN(mme.DefaultERABID)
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

func establishResumeForTest(m *mme.MME, ue *mme.UeContext, conn mme.S1APWriter, enbUEID s1ap.ENBUES1APID) {
	c := m.NewUeConn(conn, enbUEID)
	c.ServingTAI = servedAttachTAI
	m.AttachUeConn(context.Background(), ue, c)
	c.MarkSecureExchangeEstablished()
}

func (f *fakeCredStore) AdvanceSequenceNumber(_ context.Context, imsi, resyncAuts, resyncRand string) (*udm.AdvancedCredentials, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	sub, ok := f.subs[imsi]
	if !ok {
		return nil, fmt.Errorf("subscriber %s: %w", imsi, udm.ErrSubscriberUnknown)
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

func (f *fakeSessionManager) BindControlPlane(_ context.Context, ref string) error {
	f.boundControlPlane = append(f.boundControlPlane, ref)

	return nil
}

func (f *fakeSessionManager) SendUplinkData(_ context.Context, ref string, packet []byte) error {
	f.uplinkData = append(f.uplinkData, uplinkPacket{ref: ref, packet: packet})

	if f.onUplink != nil {
		f.onUplink()
	}

	return nil
}
