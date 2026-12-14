// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"testing"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/sqn"
	"github.com/ellanetworks/core/internal/udm"
	"github.com/ellanetworks/core/nas/eps"
)

func idleRegisteredUE(t *testing.T, m *MME) *UeContext {
	t.Helper()

	ue, _ := securedUE(t, m)
	ue.SetUESecurityCapability(eps.UENetworkCapability{EEA: 0xf0, EIA: 0x70}, nil, MintAuthProofForAttachRequest())
	testPDN(ue).SgwFTEID = testSGWFTEID

	group, code, err := m.MmeIdentity(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := m.ReallocateGUTI(t.Context(), ue, models.PlmnID{Mcc: "001", Mnc: "01"}, group, code); err != nil {
		t.Fatal(err)
	}

	served, err := m.ServedTAIs(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	ue.AllocateRegistrationArea(served)

	m.FreeUeConn(t.Context(), ue)

	return ue
}

var (
	testUEIP         = netip.AddrFrom4([4]byte{10, 45, 0, 2})
	testUEIPv6Prefix = netip.MustParseAddr("2001:db8:1::")
	testUEIPv6IID    = [8]byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88}
	testSGWFTEID     = models.FTEID{TEID: 0x1234, Addr: netip.AddrFrom4([4]byte{10, 3, 0, 2})}
)

type fakeSessionManager struct {
	forwardingTEID    uint32
	forwardingIPv6    netip.Addr
	forwardingErr     error
	forwardingTargets []models.FTEID
	forwardingClosed  []string
	forwardingCtxErrs []error
	idleTransfers     []idleEPSTransfer
	idleTransferErr   error
	lastRequest       models.EPSBearerRequest
	createErr         error
	dedicated         []models.DedicatedBearerContext
	modifiedENB       models.FTEID
	boundDedicated    []models.DedicatedBearerEndpoint
	released          bool
	releaseCauses     []models.SessionReleaseRequest
	deactivated       bool
	reconciled        []string
	apnSubscriptions  map[string]*models.APNSubscription

	outcomeMu   sync.Mutex
	concluded   []bearerModificationOutcome
	activated   []dedicatedOutcome
	dropped     []dedicatedOutcome
	modified    []modificationOutcome
	moved       []dedicatedOutcome
	withheld    []uint32
	activateErr error
	moveErr     error
	modifyErr   error

	suppressCalls         int
	clearSuppressionCalls int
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

	return models.EPSBearer{
		Ref:          fmt.Sprintf("idle-ref-%d", pduSessionID),
		PDNType:      eps.PDNTypeIPv4,
		IPv4:         testUEIP,
		SGW:          testSGWFTEID,
		PDUSessionID: pduSessionID,
		Snssai:       snssai,
	}, nil
}

func (f *fakeSessionManager) UpdateAPNSubscription(_ context.Context, ref string, sub *models.APNSubscription) {
	if f.apnSubscriptions == nil {
		f.apnSubscriptions = map[string]*models.APNSubscription{}
	}

	f.apnSubscriptions[ref] = sub
}

func (f *fakeSessionManager) CreateEPSSession(_ context.Context, req models.EPSBearerRequest) (models.EPSBearer, error) {
	f.lastRequest = req

	if f.createErr != nil {
		return models.EPSBearer{}, f.createErr
	}

	pdnType := req.RequestedPDNType
	if pdnType == 0 {
		pdnType = 1
	}

	bearer := models.EPSBearer{PDNType: eps.PDNType(pdnType), SGW: testSGWFTEID, Dedicated: f.dedicated, ControlPlaneOnly: req.ControlPlaneOnly}

	if pdnType == 1 || pdnType == 3 {
		bearer.IPv4 = testUEIP
	}

	if pdnType == 2 || pdnType == 3 {
		bearer.IPv6Prefix = testUEIPv6Prefix
		bearer.IPv6IID = testUEIPv6IID
	}

	return bearer, nil
}

func (f *fakeSessionManager) ModifyEPSSession(_ context.Context, _ string, _ uint8, enb models.FTEID, dedicated []models.DedicatedBearerEndpoint) error {
	if f.modifyErr != nil {
		return f.modifyErr
	}

	f.modifiedENB = enb
	f.boundDedicated = dedicated

	return nil
}

func (f *fakeSessionManager) DeactivateEPSSession(_ context.Context, _ string) error {
	f.deactivated = true

	return nil
}

func (f *fakeSessionManager) HandleEPSPagingFailure(_ context.Context, _ string, _ uint8, _ models.EPSPagingFailureCause) error {
	f.suppressCalls++
	return nil
}

func (f *fakeSessionManager) ClearEPSPagingSuppression(_ context.Context, _ string, _ uint8) error {
	f.clearSuppressionCalls++
	return nil
}

func (f *fakeSessionManager) ReleaseEPSSession(_ context.Context, _ string, cause models.SessionReleaseRequest) error {
	f.outcomeMu.Lock()
	f.released = true
	f.releaseCauses = append(f.releaseCauses, cause)
	f.outcomeMu.Unlock()

	return nil
}

func (f *fakeSessionManager) wasReleased() bool {
	f.outcomeMu.Lock()
	defer f.outcomeMu.Unlock()

	return f.released
}

func (f *fakeSessionManager) ReconcileSession(_ context.Context, ref string) error {
	f.reconciled = append(f.reconciled, ref)

	return nil
}

func (f *fakeSessionManager) CommitEPSBearerModification(_ context.Context, ref string, accepted bool) {
	f.outcomeMu.Lock()
	defer f.outcomeMu.Unlock()

	f.concluded = append(f.concluded, bearerModificationOutcome{ref: ref, accepted: accepted})
}

type dedicatedOutcome struct {
	ref  string
	teid uint32
	ebi  uint8
	enb  models.FTEID
}

func (f *fakeSessionManager) DedicatedBearerActivated(_ context.Context, ref string, teid uint32, ebi uint8, enb models.FTEID) error {
	f.outcomeMu.Lock()
	defer f.outcomeMu.Unlock()

	f.activated = append(f.activated, dedicatedOutcome{ref: ref, teid: teid, ebi: ebi, enb: enb})

	return f.activateErr
}

func (f *fakeSessionManager) DedicatedBearerMoved(_ context.Context, ref string, teid uint32, enb models.FTEID) error {
	f.outcomeMu.Lock()
	defer f.outcomeMu.Unlock()

	f.moved = append(f.moved, dedicatedOutcome{ref: ref, teid: teid, enb: enb})

	return f.moveErr
}

type modificationOutcome struct {
	teid     uint32
	accepted bool
	outcome  models.BearerModificationOutcome
}

func (f *fakeSessionManager) DedicatedBearerModified(_ context.Context, _ string, teid uint32, outcome models.BearerModificationOutcome) {
	f.outcomeMu.Lock()
	defer f.outcomeMu.Unlock()

	f.modified = append(f.modified, modificationOutcome{teid: teid, accepted: outcome == models.ModificationCommitted, outcome: outcome})
}

func (f *fakeSessionManager) DedicatedBearerWithoutFiveGSQoS(_ context.Context, _ string, teid uint32) {
	f.outcomeMu.Lock()
	defer f.outcomeMu.Unlock()

	f.withheld = append(f.withheld, teid)
}

func (f *fakeSessionManager) withheldFiveGSQoS() []uint32 {
	f.outcomeMu.Lock()
	defer f.outcomeMu.Unlock()

	return slices.Clone(f.withheld)
}

func (f *fakeSessionManager) modifications() []modificationOutcome {
	f.outcomeMu.Lock()
	defer f.outcomeMu.Unlock()

	return slices.Clone(f.modified)
}

func (f *fakeSessionManager) DedicatedBearerReleased(_ context.Context, ref string, teid uint32) {
	f.outcomeMu.Lock()
	defer f.outcomeMu.Unlock()

	f.dropped = append(f.dropped, dedicatedOutcome{ref: ref, teid: teid})
}

func (f *fakeSessionManager) dedicatedOutcomes() (activated, dropped []dedicatedOutcome) {
	f.outcomeMu.Lock()
	defer f.outcomeMu.Unlock()

	return slices.Clone(f.activated), slices.Clone(f.dropped)
}

func (f *fakeSessionManager) outcomes() []bearerModificationOutcome {
	f.outcomeMu.Lock()
	defer f.outcomeMu.Unlock()

	return slices.Clone(f.concluded)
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
	return &db.Operator{
		Mcc:           "001",
		Mnc:           "01",
		SupportedTACs: `["1"]`,
		Ciphering:     `["AES"]`,
		Integrity:     `["AES"]`,
		AmfRegionID:   1,
		AmfSetID:      1,
	}, nil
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

func newTestMME(t *testing.T) *MME {
	t.Helper()

	return New(udm.New(newFakeCredStore(), noopKeyResolver), fakeBearerStore{}, &fakeSessionManager{})
}

func testPDN(ue *UeContext) *PdnConnection {
	return ue.EnsurePDN(DefaultERABID)
}

func mustSUPI(imsi string) etsi.SUPI {
	s, _ := etsi.NewSUPIFromIMSI(imsi)
	return s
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

func (f *fakeSessionManager) CloseEPSForwardingTunnel(ctx context.Context, ref string) error {
	f.forwardingClosed = append(f.forwardingClosed, ref)
	f.forwardingCtxErrs = append(f.forwardingCtxErrs, ctx.Err())

	return nil
}

func (f *fakeSessionManager) releaseCausesSnapshot() []models.SessionReleaseRequest {
	f.outcomeMu.Lock()
	defer f.outcomeMu.Unlock()

	return slices.Clone(f.releaseCauses)
}

func (f *fakeSessionManager) BindControlPlane(_ context.Context, _ string) error { return nil }

func (f *fakeSessionManager) SendUplinkData(_ context.Context, _ string, _ []byte) error { return nil }
