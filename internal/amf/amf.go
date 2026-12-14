// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-FileCopyrightText: 2022-present Intel Corporation
// SPDX-FileCopyrightText: 2021 Open Networking Foundation <info@opennetworking.org>
// Copyright 2019 free5GC.org
//
// Modified by Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/amf/util"
	"github.com/ellanetworks/core/internal/ausf"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/guard"
	"github.com/ellanetworks/core/internal/interworking"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/metrics"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/pws"
	"github.com/ellanetworks/core/internal/radioreg"
	"github.com/ellanetworks/core/internal/roaming"
	"github.com/ellanetworks/core/internal/serial"
	"github.com/ellanetworks/core/internal/smf"
	"github.com/ellanetworks/core/internal/smsf"
	"github.com/ellanetworks/core/internal/tracing"
	"github.com/ellanetworks/core/internal/udm"
	"github.com/ellanetworks/core/internal/util/idgenerator"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
	"github.com/ellanetworks/core/sctp"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// localTimeZone formats now's UTC offset as the TS 29.571 time-zone string
// "[+-]HH:MM[+][1-2]" carried in the Local time zone and Universal time IEs.
func localTimeZone(now time.Time) string {
	_, offset := now.Zone()
	if now.IsDST() {
		offset -= 3600
	}

	sign := "+"
	if offset < 0 {
		sign = "-"
		offset = -offset
	}

	tz := fmt.Sprintf("%s%02d:%02d", sign, offset/3600, (offset%3600)/60)
	if now.IsDST() {
		tz += "+1"
	}

	return tz
}

// Authenticator is the interface the AMF requires from the AUSF.
type Authenticator interface {
	Authenticate(ctx context.Context, supiOrSuci string, plmn models.PlmnID, resync *ausf.ResynchronizationInfo) (*ausf.UEAuthenticationCtx, error)
	Confirm(ctx context.Context, authCtxID, resStar string) (etsi.SUPI, []byte, error)
	ReportAuthenticationFailure(ctx context.Context, authCtxID string)
}

const (
	MaxValueOfAmfUeNgapID int64 = 1099511627775
	PreallocateTmsi       uint  = 20
)

type SmfSbi interface {
	smf.SessionQuerier
	CreateSmContext(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, dnn string, snssai *models.Snssai, requestType fgs.RequestType, n1Msg []byte, epsBearerIdentity uint8, target *smf.HPLMNTarget) (string, []byte, error)
	ActivateSmContext(ctx context.Context, smContextRef string) ([]byte, error)
	DeactivateSmContext(ctx context.Context, smContextRef string, preserveGBR bool) error
	ReleaseSmContext(ctx context.Context, smContextRef string, release models.SessionReleaseRequest) error
	ReleaseBarredSession(ctx context.Context, smContextRef string) error
	UpdateSmContextN1Msg(ctx context.Context, smContextRef string, n1Msg []byte) (*smf.UpdateResult, error)
	UpdateSmContextN2InfoPduResSetupRsp(ctx context.Context, smContextRef string, n2Data []byte) error
	UpdateSmContextN2InfoPduResSetupFail(ctx context.Context, smContextRef string, n2Data []byte) error
	UpdateSmContextN2InfoPduResRelRsp(ctx context.Context, smContextRef string) error
	UpdateSmContextN2InfoPduResModifyRsp(ctx context.Context, smContextRef string, n2Data []byte) error
	UpdateSmContextN2InfoPduResModifyFail(ctx context.Context, smContextRef string, n2Data []byte) error
	UpdateSmContextN2InfoNotify(ctx context.Context, smContextRef string, n2Data []byte) error
	UpdateSmContextCauseDuplicatePDUSessionID(ctx context.Context, smContextRef string) ([]byte, error)
	PrepareSmContextFromEPS(ctx context.Context, supi etsi.SUPI, pduSessionID, epsBearerIdentity uint8, dnn string, snssai *models.Snssai, target *smf.HPLMNTarget) (string, []byte, []uint8, error)
	TransferIdleTo5GS(ctx context.Context, supi etsi.SUPI, pduSessionID, epsBearerIdentity uint8, dnn string, snssai *models.Snssai, target *smf.HPLMNTarget) (string, []uint8, error)
	HandoverAdmittedFlowEBIs(smContextRef string) []uint8
	ReleaseInactiveEPSBearers(ctx context.Context, smContextRef string, ebis []uint8)
	UpdateSmContextN2HandoverPreparing(ctx context.Context, smContextRef string, n2Data []byte) ([]byte, error)
	UpdateSmContextN2HandoverPrepared(ctx context.Context, smContextRef string, n2Data []byte) ([]byte, error)
	UpdateSmContextN2HandoverComplete(ctx context.Context, smContextRef string) error
	UpdateSmContextN2HandoverCanceled(ctx context.Context, smContextRef string) error
	UpdateSmContextN2HandoverFailed(ctx context.Context, smContextRef string, n2Data []byte) error
	UpdateSmContextXnHandoverPathSwitchReq(ctx context.Context, smContextRef string, n2Data []byte) ([]byte, error)
	UpdateSmContextN2ModifyIndication(ctx context.Context, smContextRef string, n2Data []byte) ([]byte, error)
	UpdateSmContextXnHandoverFailed(ctx context.Context, smContextRef string, n2Data []byte) error
	ReconcileSession(ctx context.Context, ref string) error
	HandleN1N2TransferFailure(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, cause models.N1N2MessageTransferCause) error
	ClearPagingSuppression(ctx context.Context, supi etsi.SUPI, pduSessionID uint8) error
	RATChanged(smContextRef string)
	BindControlPlane(ctx context.Context, smContextRef string) error
	SendUplinkData(ctx context.Context, smContextRef string, packet []byte) error
	SessionControlPlaneOnly(smContextRef string) bool
	ReleaseForReactivation(ctx context.Context, smContextRef string) error
}

type NetworkFeatureSupport5GS struct {
	Enable bool
	Emc    uint8
	Emf    uint8
	Mpsi   uint8
	EmcN3  uint8
	Mcsi   uint8
}

type DBer interface {
	udm.SubscriptionStore
	GetOperator(ctx context.Context) (*db.Operator, error)
	GetNetworkSliceByID(ctx context.Context, id string) (*db.NetworkSlice, error)
	ListAllNetworkSlices(ctx context.Context) ([]db.NetworkSlice, error)
	AMFPointer() int
}

type NASHandler interface {
	HandleNAS(ctx context.Context, ue *UeConn, nasPdu []byte)
}

// LPPHandler is called by the AMF when an UL NAS Transport carries an LPP payload.
// The AMF looks up the UE by SUPI and forwards the LPP data to the handler (LMF).
type LPPHandler interface {
	ForwardLPP(ctx context.Context, supi etsi.SUPI, correlationID, lppData []byte) error
}

// Concurrency model:
//
//   - AMF.mu guards the registry and connection lifecycle: the UE, radio and conn
//     maps, the handover FSM, and the UE's GUTI/TMSI identity keys.
//   - UeContext.Mutex guards one UE's data: security context (keys, uplink NAS COUNT,
//     NH/NCC chain), mobility state, SM contexts, and the UeConn binding.
//   - UeContext.dl (nas.DownlinkSender) owns the downlink NAS COUNT under its own
//     lock. SendDownlinkNAS takes a COUNT, protects the message and writes it as one
//     step, so messages reach the UE in COUNT order (TS 24.501 §4.4.3.1, §4.4.3.3).
//
// Lock order, never reversed: UeContext.dl → AMF.mu → UeContext.Mutex.
//
// Never hold AMF.mu or UeContext.Mutex across an external call (SMF, DB, NGAP send):
// snapshot, release, then call. The exception is UeContext.dl, whose lock is held
// across the write callback; that callback must not block, take UeContext.Mutex, or
// call out to SMF, DB or the peer RAT, and one goroutine must never enter the sender
// twice.
type AMF struct {
	mu sync.RWMutex

	tmsi    *etsi.TmsiAllocator
	connIDs *idgenerator.IDGenerator

	lcsCorrelationSeq atomic.Uint32

	relocationIDs atomic.Uint64

	DBInstance               DBer
	Registrations            Registrar
	Ausf                     Authenticator
	UEs                      map[etsi.SUPI]*UeContext
	uesByTmsi                map[etsi.TMSI]*UeContext // 5G-TMSI (current and in-flight old) -> UE; the full GUTI is rebuilt from the constant GUAMI
	conns                    map[int64]*UeConn        // UE-associated NGAP connections keyed by AMF-UE-NGAP-ID
	connsByRan               map[ranConnKey]map[*UeConn]struct{}
	reg                      *radioreg.Registry[NGAPWriter, string, *Radio]
	relocatingFromEPS        map[etsi.SUPI]*fromEPSRelocation
	ranTrace                 *tracing.TraceSessions
	lastSeen                 lastSeenStore
	relativeCapacity         atomic.Uint32
	Name                     string
	NetworkFeatureSupport5GS *NetworkFeatureSupport5GS
	T3502Value               time.Duration
	T3512Value               time.Duration
	TimeZone                 string // "[+-]HH:MM[+][1-2]", Refer to TS 29.571 Simple Data Types
	T3513Cfg                 guard.TimerValue
	NASGuardCfg              guard.TimerValue
	N2SetupGuardCfg          guard.TimerValue
	ICSGuardCfg              guard.TimerValue
	handoverGuardTimeout     time.Duration
	Session                  SmfSbi
	NAS                      NASHandler
	LPPHandler               LPPHandler
	SMS                      smsf.Handler
	IMSVoice                 IMSVoice
	Emergency                Emergency
	Warnings                 pws.Store
	pwsRestarts              *pws.RestartFilter
	EPS                      interworking.EPSPeer
	HPLMN                    *roaming.AMFHPLMN
	Roaming                  RoamingStore
	N26                      roaming.N26Policy

	home serial.KeyedQueue

	handoversToEPS interworking.HandoverGroup
	smsDecisionMu  sync.RWMutex
}

func (a *AMF) HandoverGuardTimeout() time.Duration {
	return a.handoverGuardTimeout
}

func (a *AMF) allocateTMSI(ctx context.Context) (etsi.TMSI, error) {
	val, err := a.tmsi.Allocate(ctx)
	if err != nil {
		return val, fmt.Errorf("could not allocate TMSI: %v", err)
	}

	return val, nil
}

func (a *AMF) allocateAmfUeNgapID() (models.AmfUeNgapID, error) {
	val, err := a.connIDs.Allocate()
	if err != nil {
		return -1, fmt.Errorf("could not allocate AmfUeNgapID: %v", err)
	}

	return models.AmfUeNgapID(val), nil
}

// CommitUEIdentity indexes the UE by SUPI and supersedes any prior context for the
// same subscriber, so a subscriber maps to exactly one context. The new context is
// indexed atomically, capturing any prior context under the registry lock; that prior
// context is then fully torn down — including external SMF session release — outside
// the lock, its guarded SUPI-delete leaving the new index intact. The AuthProof
// witnesses that the registration was authenticated first, so an unauthenticated
// registration citing a victim's identity can never index itself or tear down the
// victim's context (TS 24.501 §5.5.1.2.8 f).
func (amf *AMF) CommitUEIdentity(ctx context.Context, ue *UeContext, _ AuthProof) error {
	if !ue.supi.IsValid() {
		return fmt.Errorf("supi is empty")
	}

	amf.mu.Lock()
	old, superseded := amf.UEs[ue.supi]
	superseded = superseded && old != ue
	amf.UEs[ue.supi] = ue
	ue.smf = amf.Session
	ue.sms = amf.SMS

	if ue.supi.IsIMSI() {
		var radioID, radioName string
		if conn := ue.active.Load(); conn != nil {
			radioID, radioName = conn.radioIDName()
		}

		amf.lastSeen.record(ue.supi.IMSI(), radioID, radioName, ue.lastSeenTime())
	}

	amf.mu.Unlock()

	if superseded {
		ue.trace.TakeOver(&old.trace)
		amf.DeregisterAndRemoveUeContext(ctx, old, models.ReleaseFor(models.ReleaseDeregistration))
	}

	return nil
}

func (amf *AMF) CarrySubscriberSessions(ue *UeContext) {
	if ue == nil {
		return
	}

	supi := ue.Supi()
	if !supi.IsValid() {
		return
	}

	amf.mu.RLock()
	held := amf.UEs[supi]
	amf.mu.RUnlock()

	if held == nil || held == ue {
		return
	}

	carried := held.takeSmContexts()
	if len(carried) == 0 {
		return
	}

	ue.adoptSmContexts(carried)

	logger.AmfLog.Info("carried the subscriber's PDU sessions onto the re-authenticated context",
		logger.SUPI(supi.String()), zap.Int("sessions", len(carried)))
}

func (amf *AMF) ServesUeContext(ue *UeContext) bool {
	if ue == nil {
		return false
	}

	supi := ue.Supi()
	if !supi.IsValid() {
		return false
	}

	held, ok := amf.LookupUeBySupi(supi)

	return ok && held == ue
}

// claimRelease atomically marks the RAN UE as having a UE Context Release Command in
// flight, returning false when one already is, so a duplicate is suppressed. The flag
// is not cleared: a completed release removes the RAN UE, and a failed send leaves it
// claimed.
func (amf *AMF) claimRelease(ueConn *UeConn) bool {
	amf.mu.Lock()
	defer amf.mu.Unlock()

	if ueConn.releasing {
		return false
	}

	ueConn.releasing = true

	return true
}

func (amf *AMF) claimReleaseWithAction(ueConn *UeConn, action RelAction) bool {
	amf.mu.Lock()
	defer amf.mu.Unlock()

	if ueConn.releasing {
		return false
	}

	ueConn.releasing = true
	ueConn.SetReleaseAction(action)

	return true
}

func (amf *AMF) ReleaseClaimed(ueConn *UeConn) bool {
	amf.mu.Lock()
	defer amf.mu.Unlock()

	return ueConn.releasing
}

func (amf *AMF) DeregisterAndRemoveUeContext(ctx context.Context, ue *UeContext, release models.SessionReleaseRequest) {
	// Defuse idle-mode supervision so a mobile-reachable/implicit-dereg callback
	// cannot fire against a UE being torn down (e.g. network-initiated
	// deregistration of an idle UE).
	amf.stopIdleTimers(ue)

	// Capture the connection before Deregister releases it (Release clears ue.active but
	// leaves conn.ue intact).
	ueConn := ue.active.Load()

	ue.Deregister(ctx, release)

	// Only remove the UeConn if it still belongs to this context: a fresh re-registration
	// transfers the shared radio connection to a new context before this superseded husk is
	// torn down, and removing it then would kill the live registration.
	if ueConn != nil && ueConn.ue.Load() == ue {
		err := amf.RemoveUeConn(ctx, ueConn)
		if err != nil {
			logger.AmfLog.Error("failed to remove RAN UE", zap.Error(err))
		}
	}

	if supi := ue.Supi(); supi.IsIMSI() {
		amf.lastSeen.refresh(supi.IMSI(), "", "", ue.lastSeenTime())
	}

	amf.mu.Lock()
	amf.releaseTmsisLocked(ue)
	amf.endRelocationFromEPSLocked(ue.supi, ue)

	// Only delete the SUPI index if it still points to this context: an authenticated
	// re-registration indexes the new context under the same SUPI before this superseded
	// context is torn down, and deleting unconditionally would drop the live registration.
	if ue.supi.IsValid() && amf.UEs[ue.supi] == ue {
		delete(amf.UEs, ue.supi)

		if !amf.purgeVisitor(ue, ue.supi) {
			amf.purgeRegistration(ue.supi)
		}
	}

	amf.mu.Unlock()

	ue.trace.Release()
}

func (amf *AMF) DeregisterSubscriber(ctx context.Context, supi etsi.SUPI) {
	ue, ok := amf.LookupUeBySupi(supi)
	if !ok {
		logger.AmfLog.Debug("UE with SUPI not found", logger.SUPI(supi.String()))
		return
	}

	ue.connMu.Lock()
	defer ue.connMu.Unlock()

	// A connected UE with a security context is told to deregister over the air,
	// guarded by T3522; the accept — or T3522 exhaustion — then removes the
	// context. An idle or unsecured UE cannot be signalled, so it is removed
	// locally.
	amf.DeregisterUE(ctx, ue, models.ReleaseFor(models.ReleaseSubscriptionWithdrawn), NetworkDeregistration{})
}

func (amf *AMF) LookupUeBySupi(supi etsi.SUPI) (*UeContext, bool) {
	amf.mu.RLock()
	defer amf.mu.RUnlock()

	value, ok := amf.UEs[supi]
	if !ok {
		return nil, false
	}

	return value, true
}

func (amf *AMF) NewRadio(conn *sctp.SCTPConn) (*Radio, error) {
	if conn == nil {
		return nil, fmt.Errorf("SCTP connection is not available")
	}

	remoteAddr := conn.RemoteAddr()

	if remoteAddr == nil {
		return nil, fmt.Errorf("remote address is not available")
	}

	now := time.Now()
	radio := Radio{
		amf:           amf,
		supportedTAIs: make([]SupportedTAI, 0),
		Conn:          conn,
		connectedAt:   now,
		address:       remoteAddr.String(),
	}

	radio.SetLastSeenAt(now)

	amf.mu.Lock()
	defer amf.mu.Unlock()

	radio.refreshLogLocked()
	amf.reg.Track(conn, &radio)

	return &radio, nil
}

func (amf *AMF) FindRadioByConn(conn *sctp.SCTPConn) (*Radio, bool) {
	amf.mu.RLock()
	defer amf.mu.RUnlock()

	return amf.reg.Radio(conn)
}

func radioIDOf(radio *Radio) string {
	key, ok := radio.IDKey()
	if !ok {
		return ""
	}

	return key
}

func (amf *AMF) FindConnectedRadioByRanID(ranNodeID models.GlobalRanNodeID) (*Radio, bool) {
	key, ok := ranNodeID.Ref()
	if !ok {
		return nil, false
	}

	amf.mu.RLock()
	defer amf.mu.RUnlock()

	return amf.reg.FindConnected(key)
}

// ClaimRanID assigns ranNodeID to radio, evicting any other radio holding the
// same Global RAN Node ID. Returns the evicted radio, or nil.
//
// UE contexts are released on both the evicted radio and radio itself: NG Setup
// re-initialises the NGAP UE-related contexts unless the two nodes agree to
// retain them (TS 38.413 §8.7.1.1), and Ella Core never offers UE retention. A
// gNB repeating NG Setup on its existing association — what an SCTP restart
// produces — would otherwise keep UEs the gNB has already forgotten.
func (amf *AMF) ClaimRanID(ctx context.Context, radio *Radio, ranNodeID ngap.GlobalRANNodeID, advertisedCapacity uint8) (*Radio, error) {
	newID, err := util.RANNodeIDToModels(ranNodeID)
	if err != nil {
		return nil, err
	}

	key, ok := newID.Ref()
	if !ok {
		return nil, fmt.Errorf("amf: Global RAN Node ID %s carries no node identity", newID.String())
	}

	amf.mu.Lock()

	evicted, _ := amf.reg.ClaimedBy(key)
	if evicted == radio || (evicted != nil && !evicted.connected()) {
		evicted = nil
	}

	if evicted != nil {
		delete(amf.reg.ByConn, evicted.Conn)
	}

	if oldKey, ok := models.RanNodeIDKey(radio.RanID); ok && oldKey != key {
		amf.reg.Unclaim(oldKey)
	}

	radio.RanID = &newID
	radio.refreshLogLocked()
	radio.advertisedCapacity = &advertisedCapacity
	radio.retryNotBefore = time.Time{}
	radio.guamiUnavailableSent = false
	amf.reg.Claim(key, radio)
	amf.mu.Unlock()

	amf.RemoveAllUeInRan(ctx, radio)

	if evicted != nil {
		amf.RemoveAllUeInRan(ctx, evicted)

		if evicted.Conn != nil {
			// Aborted, not shut down: the incumbent has been superseded and a
			// graceful close would stall this NG Setup until it times out.
			_ = evicted.Abort()
		}
	}

	return evicted, nil
}

// RebindRanID re-keys a connected radio onto the Global RAN Node ID a RAN
// CONFIGURATION UPDATE carries, so the TNLA stays associated with the right
// NG-C interface instance (TS 38.413 §8.7.2.2).
//
// Unlike ClaimRanID it leaves every UE context alone, because §8.7.2.1 states
// the procedure "does not affect existing UE-related contexts, if any". For the
// same reason it never evicts an incumbent holding the same identity: it reports
// false and leaves the registry untouched, so a conflicting update costs nobody
// their sessions.
func (amf *AMF) RebindRanID(radio *Radio, ranNodeID ngap.GlobalRANNodeID) (bool, error) {
	newID, err := util.RANNodeIDToModels(ranNodeID)
	if err != nil {
		return false, err
	}

	key, ok := newID.Ref()
	if !ok {
		return false, fmt.Errorf("amf: Global RAN Node ID %s carries no node identity", newID.String())
	}

	amf.mu.Lock()
	defer amf.mu.Unlock()

	if holder, taken := amf.reg.ClaimedBy(key); taken && holder != radio && holder.connected() {
		return false, nil
	}

	if oldKey, ok := models.RanNodeIDKey(radio.RanID); ok && oldKey == key {
		return true, nil
	} else if ok {
		amf.reg.Unclaim(oldKey)
		amf.lastSeen.rekey(oldKey, key)
	}

	radio.RanID = &newID
	radio.refreshLogLocked()
	amf.reg.Claim(key, radio)

	return true, nil
}

func (amf *AMF) ListRadios() []RadioInfo {
	amf.mu.Lock()
	defer amf.mu.Unlock()

	radios := amf.reg.All()

	out := make([]RadioInfo, 0, len(radios))
	for _, ran := range radios {
		out = append(out, ran.info())
	}

	return out
}

func identifiedBy(key string) func(*Radio) bool {
	return func(r *Radio) bool {
		k, ok := models.RanNodeIDKey(r.RanID)

		return ok && k == key
	}
}

// ConnectedRadios returns the live radios, for internal send paths (paging, drain)
// that must reach the connection. Never hand these to the API — use ListRadios.
func (amf *AMF) ConnectedRadios() []*Radio {
	amf.mu.RLock()
	defer amf.mu.RUnlock()

	return amf.reg.Connected()
}

func (amf *AMF) SetupCompleteRadios() []*Radio {
	amf.mu.RLock()
	defer amf.mu.RUnlock()

	connected := amf.reg.Connected()
	out := make([]*Radio, 0, len(connected))

	for _, ran := range connected {
		if ran.RanID != nil {
			out = append(out, ran)
		}
	}

	return out
}

func (amf *AMF) CountRadios() int {
	amf.mu.RLock()
	defer amf.mu.RUnlock()

	return amf.reg.CountConnected()
}

func (amf *AMF) CountRegisteredSubscribers() int {
	own, roamers := amf.CountRegisteredSubscribersByRoaming()

	return own + roamers
}

func (amf *AMF) CountRegisteredSubscribersByRoaming() (own, roamers int) {
	amf.mu.RLock()
	defer amf.mu.RUnlock()

	for _, ue := range amf.UEs {
		if ue.State() != Registered {
			continue
		}

		if ue.IsVisitor() {
			roamers++
		} else {
			own++
		}
	}

	return own, roamers
}

func (amf *AMF) DisconnectRadioOnConnLoss(ran *Radio) {
	ctx, span := guardSpan(trace.SpanContext{}, "amf/reclaim_on_conn_loss", "gNB disconnect", 0)
	defer span.End()

	amf.DisconnectRadio(ctx, ran)
}

func (amf *AMF) DisconnectRadio(ctx context.Context, ran *Radio) {
	amf.RemoveAllUeInRan(ctx, ran)

	amf.mu.Lock()
	defer amf.mu.Unlock()

	ran.advertisedCapacity = nil
	ran.retryNotBefore = time.Time{}
	ran.guamiUnavailableSent = false

	amf.reg.Disconnect(ran.Conn, ran)

	ran.Log(ctx).Info("Radio disconnected", logger.RAT(metrics.RAT5G))
}

func (amf *AMF) FindRadioInfoByRanID(ranNodeID models.GlobalRanNodeID) (RadioInfo, bool) {
	key, ok := ranNodeID.Ref()
	if !ok {
		return RadioInfo{}, false
	}

	amf.mu.Lock()
	defer amf.mu.Unlock()

	radio, ok := amf.reg.ClaimedBy(key)
	if !ok {
		return RadioInfo{}, false
	}

	return radio.info(), true
}

func (amf *AMF) ForgetRadio(ranNodeID models.GlobalRanNodeID) error {
	key, ok := ranNodeID.Ref()
	if !ok {
		return ErrRadioNotFound
	}

	amf.mu.Lock()
	defer amf.mu.Unlock()

	online, forgotten := amf.reg.Forget(identifiedBy(key))

	switch {
	case online:
		return ErrRadioOnline
	case forgotten == 0:
		return ErrRadioNotFound
	}

	return nil
}

func (amf *AMF) OfflineRadioCountForTest() int {
	amf.mu.Lock()
	defer amf.mu.Unlock()

	return amf.reg.CountOffline()
}

func (amf *AMF) SetRadioRetentionForTest(ttl time.Duration, maxOffline int, now func() time.Time) {
	amf.mu.Lock()
	defer amf.mu.Unlock()

	amf.reg.SetRetention(ttl, maxOffline, now)
}

// IndexRadioForTest registers a directly-constructed radio in both the
// by-connection and by-RAN-ID maps, mirroring NewRadio followed by ClaimRanID.
// For tests that build a Radio with its RanID already set.
func (amf *AMF) IndexRadioForTest(conn *sctp.SCTPConn, radio *Radio) {
	amf.mu.Lock()
	defer amf.mu.Unlock()

	radio.amf = amf

	if radio.Conn == nil {
		radio.Conn = conn
	}

	amf.reg.Track(radio.Conn, radio)

	if key, ok := models.RanNodeIDKey(radio.RanID); ok {
		amf.reg.Claim(key, radio)
	}
}

func (amf *AMF) LookupUeConn(amfUeNgapID models.AmfUeNgapID) *UeConn {
	amf.mu.RLock()
	defer amf.mu.RUnlock()

	return amf.conns[int64(amfUeNgapID)]
}

// NetworkFeatureSupport returns the 5GS network feature support config.
// If not configured, returns a zero-value struct with Enable set to true (the default).
func (amf *AMF) NetworkFeatureSupport() NetworkFeatureSupport5GS {
	if amf.NetworkFeatureSupport5GS != nil {
		return *amf.NetworkFeatureSupport5GS
	}

	return NetworkFeatureSupport5GS{Enable: true}
}

// New creates a fully initialized AMF. Call Start to open the N2 listener.
func New(db DBer, ausf Authenticator, smf SmfSbi) *AMF {
	a := &AMF{
		UEs:                      make(map[etsi.SUPI]*UeContext),
		uesByTmsi:                make(map[etsi.TMSI]*UeContext),
		conns:                    make(map[int64]*UeConn),
		connsByRan:               make(map[ranConnKey]map[*UeConn]struct{}),
		reg:                      radioreg.New[NGAPWriter, string, *Radio](DefaultRadioOfflineTTL, DefaultMaxOfflineRadios, time.Now),
		relocatingFromEPS:        make(map[etsi.SUPI]*fromEPSRelocation),
		DBInstance:               db,
		Ausf:                     ausf,
		Session:                  smf,
		tmsi:                     etsi.NewTMSIAllocator(),
		connIDs:                  idgenerator.NewGenerator(1, MaxValueOfAmfUeNgapID),
		Name:                     "amf",
		TimeZone:                 localTimeZone(time.Now()),
		T3502Value:               720 * time.Second,
		T3512Value:               3600 * time.Second,
		T3513Cfg:                 defaultTimerCfg,
		NASGuardCfg:              defaultTimerCfg,
		N2SetupGuardCfg:          defaultN2SetupGuardCfg,
		ICSGuardCfg:              guard.TimerValue{Enable: true, ExpireTime: defaultICSGuardTimeout},
		handoverGuardTimeout:     defaultHandoverGuardTimeout,
		NetworkFeatureSupport5GS: &NetworkFeatureSupport5GS{Enable: true},
		pwsRestarts:              pws.NewRestartFilter(),
	}

	a.relativeCapacity.Store(uint32(DefaultRelativeCapacity))

	return a
}

// defaultHandoverGuardTimeout bounds an N2 handover from HANDOVER REQUIRED to
// HANDOVER NOTIFY. It is generous relative to the source gNB's
// TNGRELOCprep/TNGRELOCOverall so a normal handover completes first; it fires
// only when the target gNB never answers (TS 38.413), abandoning the
// half-prepared handover so a silent target cannot pin the UE's N2Handover
// procedure.
const defaultHandoverGuardTimeout = 10 * time.Second

const defaultICSGuardTimeout = 15 * time.Second

var defaultN2SetupGuardCfg = guard.TimerValue{
	Enable:     true,
	ExpireTime: 10 * time.Second,
}

var defaultTimerCfg = guard.TimerValue{
	Enable:        true,
	ExpireTime:    6 * time.Second,
	MaxRetryTimes: 4,
}

// NewUeConn allocates a new RAN UE context on the given radio.
func (a *AMF) NewUeConn(radio *Radio, ranUeNgapID models.RanUeNgapID) (*UeConn, error) {
	amfUeNgapID, err := a.allocateAmfUeNgapID()
	if err != nil {
		return nil, fmt.Errorf("error allocating amf ue ngap id: %+v", err)
	}

	ueConn := &UeConn{
		AmfUeNgapID: amfUeNgapID,
		amf:         a,
	}
	ueConn.setConn(radio.Conn)
	ueConn.setRanUeNgapID(ranUeNgapID)
	ueConn.bindLogFields(radio.LogFields())

	a.mu.Lock()
	ueConn.setRadio(radioIDOf(radio), radio.name)
	a.conns[int64(amfUeNgapID)] = ueConn
	a.indexConnLocked(ueConn)
	a.mu.Unlock()

	return ueConn, nil
}

// Leaving the mobile-reachable or implicit-deregistration timers armed lets a
// deregistration reach the SMF, and through it the UPF, after both have closed.
// The three families each need their own lock.
func (amf *AMF) StopAllTimers(ctx context.Context) {
	amf.mu.Lock()

	ues := make([]*UeContext, 0, len(amf.UEs))
	for _, ue := range amf.UEs {
		ues = append(ues, ue)
	}

	conns := make([]*UeConn, 0, len(amf.conns))
	for _, c := range amf.conns {
		conns = append(conns, c)
	}

	// Bumping idleGen defuses a callback already in flight.
	for _, ue := range ues {
		amf.stopIdleTimersLocked(ue)
	}

	amf.mu.Unlock()

	for _, ue := range ues {
		ue.PagingFailed(ctx, models.N1N2FailureCauseUnspecified)
	}

	// A UE in CM-IDLE has no connection and a bare connection has no UE, so
	// neither list alone covers both.
	for _, c := range conns {
		c.StopNASGuard(ctx)
		c.releaseGuard.Stop()
	}
}

// GetUELocation returns the UserLocation for a registered UE, or false if the UE
// is not found in the AMF's UE pool.
func (amf *AMF) GetUELocation(supi etsi.SUPI) (models.UserLocation, bool) {
	ue, ok := amf.LookupUeBySupi(supi)
	if !ok {
		return models.UserLocation{}, false
	}

	return ue.GetUserLocation(), true
}

func (amf *AMF) IsUERegistered(supi etsi.SUPI) bool {
	ue, ok := amf.LookupUeBySupi(supi)
	if !ok {
		return false
	}

	return ue.State() == Registered
}

// RefreshLocation starts an active location refresh in the background, returning immediately.
func (amf *AMF) RefreshLocation(ctx context.Context, supi etsi.SUPI) error {
	ue, ok := amf.LookupUeBySupi(supi)
	if !ok {
		return fmt.Errorf("UE not found")
	}

	ueConn, _, err := amf.connOrPage(ctx, ue, models.N1N2MessageTransferRequest{})
	if ueConn == nil {
		var rejected *models.N1N2MessageTransferError
		if errors.As(err, &rejected) {
			return nil
		}

		return err
	}

	if err := ueConn.SendLocationReportingControl(ctx, ngap.EventTypeDirect); err != nil {
		return err
	}

	logger.AmfLog.Info("location refresh triggered via LocationReportingControl(Direct)",
		logger.SUPI(supi.String()),
		zap.Uint64("amf_ue_ngap_id", uint64(ueConn.AmfUeNgapID)),
		logger.RanUeNgapID(ueConn.RanUeNgapID()),
	)

	return nil
}

// CancelBufferedN1N2 discards a buffered request of one of the given classes, once its
// consumer stops waiting for it. Matching on class
// keeps one consumer from discarding another's request.
func (amf *AMF) CancelBufferedN1N2(ctx context.Context, supi etsi.SUPI, n1 models.N1MessageClass, n2 models.N2InformationClass) {
	ue, ok := amf.LookupUeBySupi(supi)
	if !ok {
		return
	}

	if pending := ue.PagingPending(); pending != nil && pending.Req.HasClass(n1, n2) {
		ue.PagingDelivered(ctx)
	}
}
