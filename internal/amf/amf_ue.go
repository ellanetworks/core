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
	"github.com/ellanetworks/core/internal/amf/procedure"
	"github.com/ellanetworks/core/internal/fivegskeys"
	"github.com/ellanetworks/core/internal/guard"
	"github.com/ellanetworks/core/internal/interworking"
	lmfmodels "github.com/ellanetworks/core/internal/lmf/models"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/metrics"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/roaming"
	"github.com/ellanetworks/core/internal/smsf"
	"github.com/ellanetworks/core/internal/tracing"
	"github.com/ellanetworks/core/internal/util/ueauth"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
	"go.uber.org/zap"
)

type SmContext struct {
	Ref       string
	Snssai    *models.Snssai
	Dnn       string
	EBI       uint8
	FlowEBIs  []uint8
	Emergency bool

	ControlPlane bool
}

type UeContext struct {
	connMu sync.Mutex
	mu     sync.Mutex

	state        StateType
	regStep      RegStep
	stateChanged chan struct{}

	arrivedFromEPSHandover bool
	exportableToEPSUntil   time.Time

	networkDeregistration *models.SessionReleaseRequest

	plmnID          models.PlmnID
	suci            string
	supi            etsi.SUPI
	claimed         etsi.SUPI
	identityPending bool
	imei            etsi.IMEI // PEI carrying the IMEI/IMEISV (TS 23.501 §5.9.3)
	tmsi            etsi.TMSI
	oldTmsi         etsi.TMSI

	Location models.UserLocation
	Tai      models.Tai
	lastSeen atomic.Int64 // Unix nanoseconds

	registrationVersion atomic.Int64

	handover *handoverContext

	smf SmfSbi
	sms smsf.Handler

	active atomic.Pointer[UeConn]

	procedures *procedure.Registry

	secured              bool
	ueSecurityCapability *fgs.UESecurityCapability // TS 24.501 §9.11.3.54

	gmmCapability         *fgs.GMMCapability
	s1UENetworkCapability []byte
	s1ModeAttested        bool

	epsNASAlgorithmsOffered *interworking.EPSNASAlgorithms
	epsNASAlgorithms        *interworking.EPSNASAlgorithms
	epsSecurityCapability   *eps.UESecurityCapability

	ngKsi        models.NgKsi
	knasInt      [16]uint8
	knasEnc      [16]uint8
	kgnbConn     *UeConn
	kgnbCount    nas.Count
	nh           [32]uint8 // AS key-chain Next Hop (TS 33.501)
	ncc          uint8
	ulCount      nas.UplinkCounter
	dl           *nas.DownlinkSender
	sc           *nas.SecurityContext
	cipheringAlg nas.CipheringAlgorithm
	integrityAlg nas.IntegrityAlgorithm
	kamf         []uint8
	abba         []uint8

	ambr                     *models.Ambr
	allowedNssai             []models.Snssai
	registrationArea         []models.Tai
	radioCapability          []byte
	nbIoTRadioCapability     []byte
	RadioCapabilityForPaging *models.UERadioCapabilityForPaging
	DRXParameter             fgs.DRXValue // 5GS DRX cycle (TS 24.501 §9.11.3.2A)
	SmContextList            map[uint8]*SmContext

	allow4G      bool
	reservedEBIs map[uint8]uint8

	smsOverNAS           atomic.Bool
	smsRequested         atomic.Bool
	imsVoPS              atomic.Bool
	emergencySupported   atomic.Bool
	smsIndicationPending atomic.Pointer[bool]
	smsIndicationSent    atomic.Pointer[bool]
	smsMu                sync.Mutex
	smsIndicated         bool

	mobileReachableTimer        guard.Guard
	implicitDeregistrationTimer guard.Guard
	activeTimer                 guard.Guard
	idleGen                     uint64

	powerSaving       PowerSaving
	powerSavingGrant  PowerSavingGrant
	asleep            atomic.Bool
	coverage          coverage
	extendedNASTimers atomic.Bool
	nbIoT             atomic.Bool
	ciot              CIoT
	enteredNBIoT      atomic.Bool

	controlPlaneDownlink controlPlaneBuffer

	radioMu           sync.RWMutex
	radioMeasurements *lmfmodels.RadioMeasurements

	nrppaMu       sync.RWMutex
	nrppaMessages []NRPPaMessage

	nrppaRoutingIDs map[int64]struct{}

	paging pagingProc

	visitor *roaming.Visitor5G
	trace   tracing.UETrace
}

func NewUeContext() *UeContext {
	ue := &UeContext{
		state:            Deregistered,
		SmContextList:    make(map[uint8]*SmContext),
		registrationArea: make([]models.Tai, 0),
		procedures:       procedure.NewRegistry(logger.AmfLog),
		tmsi:             etsi.InvalidTMSI,
		oldTmsi:          etsi.InvalidTMSI,
		dl:               nas.NewDownlinkSender(protectDownlink),
	}

	return ue
}

func NewUeContextForSubscriberOf(prev *UeContext) *UeContext {
	prev.mu.Lock()
	supi, suci, plmnID := prev.supi, prev.suci, prev.plmnID
	prev.mu.Unlock()

	fresh := NewUeContext()
	fresh.suci = suci
	fresh.plmnID = plmnID
	fresh.SetSupi(supi)

	return fresh
}

func (ue *UeContext) Tmsi() etsi.TMSI {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.tmsi
}

func (ue *UeContext) OldTmsi() etsi.TMSI {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.oldTmsi
}

func (ue *UeContext) Procedures() *procedure.Registry {
	return ue.procedures
}

func (ue *UeContext) BeginKeyChainProc(t procedure.Type) bool {
	if ue.procedures == nil {
		return true
	}

	return ue.procedures.Begin(t) == nil
}

func (ue *UeContext) EndKeyChainProc(t procedure.Type) {
	if ue.procedures != nil {
		ue.procedures.End(t)
	}
}

func (ue *UeContext) endKeyChainProcs() {
	ue.EndKeyChainProc(procedure.SecurityMode)
	ue.EndKeyChainProc(procedure.N2Handover)
	ue.EndKeyChainProc(procedure.PathSwitch)
}

func (ue *UeContext) SuperviseKeyChainProc(t procedure.Type, deadline time.Time, cancel procedure.CancelFunc) {
	if ue.procedures != nil {
		_ = ue.procedures.Supervise(t, deadline, cancel)
	}
}

func (ue *UeContext) Conn() *UeConn {
	if ue == nil {
		return nil
	}

	return ue.active.Load()
}

func (a *AMF) servesUe(ue *UeContext, ueConn *UeConn) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if ueConn.ue.Load() != ue {
		return false
	}

	cur := ue.active.Load()

	return cur == nil || cur == ueConn
}

func lockConnOwner(ueConn *UeConn) *UeContext {
	for {
		ue := ueConn.UeContext()
		if ue == nil {
			return nil
		}

		ue.connMu.Lock()

		if ueConn.UeContext() == ue {
			return ue
		}

		ue.connMu.Unlock()
	}
}

func (a *AMF) attachUeConnLocked(ctx context.Context, ue *UeContext, ueConn *UeConn) *UeConn {
	oldUeConn := ue.active.Load()

	ueConn.ue.Store(ue)
	ueConn.displaced.Store(false)
	ueConn.bindSupi(ue.Supi())

	var displaced *UeConn

	if oldUeConn != nil && oldUeConn != ueConn {
		if oldUeConn.ue.Load() == ue {
			oldUeConn.Log(ctx).Info("Detached UeContext from previous UeConn")
			oldUeConn.ue.Store(nil)
			oldUeConn.displaced.Store(true)
			displaced = oldUeConn
		}
	}

	now := time.Now()
	ue.lastSeen.Store(now.UnixNano())

	if supi := ue.Supi(); supi.IsIMSI() {
		radioID, radioName := ueConn.radioIDName()
		a.lastSeen.record(supi.IMSI(), radioID, radioName, now)
	}

	ue.active.Store(ueConn)

	ueConn.PublishLocation(ue)

	if ueConn.AccessReported {
		ue.mu.Lock()
		ue.setRadioAccessLocked(ueConn.CEModeBSupported, ueConn.LTEM, ueConn.RedCap)
		ue.setNBIoT(ueConn.NBIoT)
		ue.mu.Unlock()
	}

	a.stopIdleTimersLocked(ue)
	ue.PagingAnswered()

	return displaced
}

func (a *AMF) AttachUeConn(ctx context.Context, ue *UeContext, ueConn *UeConn) {
	if ueConn == nil {
		return
	}

	ue.connMu.Lock()
	defer ue.connMu.Unlock()

	a.mu.Lock()
	displaced := a.attachUeConnLocked(ctx, ue, ueConn)
	a.mu.Unlock()

	if displaced != nil {
		a.deactivateDisplacedUserPlane(ctx, ue, displaced)

		displaced.SendUEContextReleaseCommand(ctx,
			ngap.CauseNASNormalRelease.Cause())
	}

	a.clearPagingSuppression(ctx, ue)

	ue.TraceConnection(ctx)
}

// deactivateDisplacedUserPlane buffers the user plane the displaced connection was
// carrying, before its release command goes out, so a concurrent downlink is buffered for
// paging instead of being forwarded to a RAN endpoint that is going away (TS 23.502
// §4.2.6). Deciding here rather than when the NG-RAN node answers that command keeps the
// outcome independent of whether the answer arrives at all.
func (a *AMF) deactivateDisplacedUserPlane(ctx context.Context, ue *UeContext, displaced *UeConn) {
	if a.Session == nil {
		return
	}

	for _, pduSessionID := range displaced.activeN2Sessions() {
		smContext, ok := ue.SmContextFindByPDUSessionID(pduSessionID)
		if !ok {
			continue
		}

		displaced.SetN2SessionInactive(pduSessionID)

		if err := a.Session.DeactivateSmContext(ctx, smContext.Ref, true); err != nil {
			displaced.Log(ctx).Warn("could not deactivate the user plane of a displaced connection",
				zap.Error(err), logger.PDUSessionID(pduSessionID))
		}
	}
}

func (a *AMF) clearPagingSuppression(ctx context.Context, ue *UeContext) {
	if a.Session == nil {
		return
	}

	supi := ue.Supi()

	for id := range ue.SmContextSnapshot() {
		if err := a.Session.ClearPagingSuppression(ctx, supi, id); err != nil {
			logger.AmfLog.Warn("failed to clear paging suppression on reconnect",
				logger.SUPI(supi.String()), zap.Error(err))
		}
	}
}

func (ue *UeContext) AllocateRegistrationArea(supportedTais []models.Tai) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.registrationArea = append([]models.Tai(nil), supportedTais...)
}

func (ue *UeContext) IsAllowedNssai(targetSNssai *models.Snssai) bool {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	for _, s := range ue.allowedNssai {
		if s.Equal(*targetSNssai) {
			return true
		}
	}

	return false
}

func (ue *UeContext) SecurityContextIsValid() bool {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.secured && ue.ngKsi.Ksi != int32(nas.NoKeyAvailable)
}

func (ue *UeContext) TouchLastSeen() {
	ue.lastSeen.Store(time.Now().UnixNano())
}

func (ue *UeContext) lastSeenTime() time.Time {
	ns := ue.lastSeen.Load()
	if ns == 0 {
		return time.Time{}
	}

	return time.Unix(0, ns)
}

func (ue *UeContext) SetLastSeenForTest(t time.Time) {
	ue.lastSeen.Store(t.UnixNano())
}

type UESnapshot struct {
	Imei               string
	LastSeenAt         time.Time
	CipheringAlgorithm string
	IntegrityAlgorithm string
	Connected          bool
	Registered         bool
	IMSVoPS            bool
	Connection         *UEConnection
}

type UEConnection struct {
	AmfUeNgapID int64
	RanUeNgapID *int64
}

func (ue *UeContext) Snapshot() UESnapshot {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	conn := ue.active.Load()

	snap := UESnapshot{
		Imei:               ue.imei.IMEI(),
		LastSeenAt:         ue.lastSeenTime(),
		CipheringAlgorithm: cipheringAlgName(ue.cipheringAlg),
		IntegrityAlgorithm: integrityAlgName(ue.integrityAlg),
		Connected:          conn != nil,
		Registered:         ue.state == Registered || ue.state == DeregistrationInitiated,
		IMSVoPS:            ue.imsVoPS.Load(),
	}

	if conn != nil {
		snap.Connection = &UEConnection{AmfUeNgapID: int64(conn.AmfUeNgapID)}
		if ranID := conn.RanUeNgapID(); ranID != models.RanUeNgapIDUnspecified {
			id := int64(ranID)
			snap.Connection.RanUeNgapID = &id
		}
	}

	return snap
}

func (ue *UeContext) DeriveKamf(kseaf []byte, ngKsi models.NgKsi) error {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if !ue.supi.IsValid() || !ue.supi.IsIMSI() {
		return fmt.Errorf("supi is not a valid IMSI")
	}

	P0 := []byte(ue.supi.IMSI())
	L0 := ueauth.KDFLen(P0)
	P1 := ue.abba
	L1 := ueauth.KDFLen(P1)

	kAmfBytes, err := ueauth.GetKDFValue(kseaf, ueauth.FCForKamfDerivation, P0, L0, P1, L1)
	if err != nil {
		return fmt.Errorf("could not get kdf value: %v", err)
	}

	ue.kamf = kAmfBytes
	ue.ngKsi = ngKsi

	return nil
}

func (ue *UeContext) InstallNASSecurityContext(nea nas.CipheringAlgorithm, nia nas.IntegrityAlgorithm, _ AuthProof) error {
	ue.mu.Lock()
	ue.cipheringAlg, ue.integrityAlg = nea, nia
	err := ue.deriveAlgKeyLocked()
	sc := ue.sc

	if err == nil {
		ue.ulCount.Reset()
	}
	ue.mu.Unlock()

	if err != nil {
		ue.dl.Clear()

		return err
	}

	ue.dl.Install(sc, nas.DownlinkCounter{})

	return nil
}

func (ue *UeContext) deriveAlgKeyLocked() error {
	kenc, err := fivegskeys.DeriveKNASEnc(ue.kamf, ue.cipheringAlg)
	if err != nil {
		return err
	}

	kint, err := fivegskeys.DeriveKNASInt(ue.kamf, ue.integrityAlg)
	if err != nil {
		return err
	}

	ue.knasEnc, ue.knasInt = kenc, kint

	return ue.installSecurityContextLocked()
}

func (ue *UeContext) installSecurityContextLocked() error {
	sc, err := nas.NewSecurityContext(nas.SecurityContextOptions{
		Integrity:    ue.integrityAlg,
		Ciphering:    ue.cipheringAlg,
		IntegrityKey: ue.knasInt,
		CipherKey:    ue.knasEnc,
		// NIA0 is deliberately selectable by the operator.
		AllowNullIntegrity: ue.integrityAlg == nas.IntegrityNull,
	})
	if err != nil {
		ue.sc = nil

		return err
	}

	ue.sc = sc

	return nil
}

var ErrNoKgNBFreshness = errors.New("amf: no uplink NAS COUNT is pinned for K_gNB derivation on this connection")

func (ue *UeContext) PinKgNBFreshness(conn *UeConn) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.kgnbConn, ue.kgnbCount = conn, ue.ulCount.LastAccepted()
}

func (ue *UeContext) DeriveInitialKgNB(conn *UeConn) ([32]byte, error) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if conn == nil || ue.kgnbConn != conn {
		return [32]byte{}, ErrNoKgNBFreshness
	}

	kgnb, err := fivegskeys.DeriveKgNB(ue.kamf, ue.kgnbCount.Value())
	if err != nil {
		return [32]byte{}, err
	}

	if err := ue.deriveNHLocked(kgnb[:]); err != nil {
		return [32]byte{}, err
	}

	ue.ncc = 1

	return kgnb, nil
}

func (ue *UeContext) DeriveNH(syncInput []byte) error {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.deriveNHLocked(syncInput)
}

func (ue *UeContext) deriveNHLocked(syncInput []byte) error {
	nh, err := fivegskeys.DeriveNH(ue.kamf, syncInput)
	if err != nil {
		return err
	}

	ue.nh = nh

	return nil
}

func (ue *UeContext) AdvancePathSwitchNH() (nh [32]uint8, ncc uint8, err error) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.deriveNextNHLocked()
}

func (ue *UeContext) deriveNextNHLocked() ([32]uint8, uint8, error) {
	nh, err := fivegskeys.DeriveNH(ue.kamf, ue.nh[:])
	if err != nil {
		return [32]uint8{}, 0, err
	}

	return nh, (ue.ncc + 1) % 8, nil
}

func (ue *UeContext) ClearRegistrationRequestData() {
	conn := ue.Conn()

	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.arrivedFromEPSHandover = false

	if conn == nil {
		return
	}

	conn.RegistrationRequest = nil
	conn.RegistrationRequestPlain = nil
	conn.RegistrationType5GS = 0
	conn.IdentityTypeUsedForRegistration = 0
	conn.resyncTried = false
	conn.RetransmissionOfInitialNASMsg = false
	conn.RegistrationAcceptPlain = nil
	conn.EPSArrival = nil

	if r := ue.active.Load(); r != nil {
		r.UeContextRequest = false
	}

	for _, t := range ue.procedures.ActiveTypes() {
		ue.procedures.End(procedure.Type(t))
	}
}

func (ue *UeContext) ClearRegistrationData(ctx context.Context) {
	ue.releaseSmContexts(ctx, models.ReleaseFor(models.ReleaseDeregistration))
}

func (ue *UeContext) CreateSmContext(pduSessionID uint8, ref string, snssai *models.Snssai, dnn string) error {
	if pduSessionID < 1 || pduSessionID > 15 {
		return fmt.Errorf("invalid PDU session ID %d: must be in range 1-15 per TS 24.501", pduSessionID)
	}

	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.SmContextList[pduSessionID] = &SmContext{
		Ref:          ref,
		Snssai:       snssai,
		Dnn:          dnn,
		ControlPlane: ue.ciot.ControlPlane,
	}

	// Whatever the connection recorded under this PDU session identity belongs to the
	// session that held it before, not to this one.
	ue.active.Load().SetN2SessionInactive(pduSessionID)

	return nil
}

func (ue *UeContext) takeSmContexts() map[uint8]*SmContext {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	taken := ue.SmContextList
	ue.SmContextList = make(map[uint8]*SmContext)

	return taken
}

func (ue *UeContext) adoptSmContexts(carried map[uint8]*SmContext) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	for pduSessionID, smContext := range carried {
		if _, held := ue.SmContextList[pduSessionID]; held {
			continue
		}

		ue.SmContextList[pduSessionID] = smContext
	}
}

func (ue *UeContext) DeleteSmContext(pduSessionID uint8) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	delete(ue.SmContextList, pduSessionID)
	ue.active.Load().SetN2SessionInactive(pduSessionID)
}

func (ue *UeContext) SmContextFindByPDUSessionID(pduSessionID uint8) (*SmContext, bool) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	smContext, ok := ue.SmContextList[pduSessionID]

	return smContext, ok
}

func protectDownlink(plain []byte, sht uint8, count nas.Count, sc *nas.SecurityContext) ([]byte, error) {
	headerType := fgs.SecurityHeaderType(sht)

	switch headerType {
	case fgs.SHTIntegrityProtected, fgs.SHTIntegrityProtectedCiphered, fgs.SHTIntegrityProtectedNewContext:
	default:
		return nil, fmt.Errorf("wrong security header type: 0x%0x", sht)
	}

	return fgs.Protect(plain, headerType, count, nas.DirectionDownlink, sc)
}

func (ue *UeContext) SendDownlinkNAS(plain []byte, sht uint8, write nas.WriteFunc) error {
	if ue == nil {
		return fmt.Errorf("amf ue is nil")
	}

	counted := func(wire []byte) error {
		metrics.NASMessage5G(metrics.DirectionOutbound, plain)

		return write(wire)
	}

	if fgs.SecurityHeaderType(sht) == fgs.SHTPlain || !ue.Secured() {
		return counted(plain)
	}

	if err := ue.dl.Send(plain, sht, counted); err != nil {
		return err
	}

	if fgs.SecurityHeaderType(sht).Ciphered() {
		ue.Conn().MarkCipheringStarted()
	}

	return nil
}

func (ue *UeContext) StopProcedureTimers(ctx context.Context) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	conn := ue.Conn()
	if conn == nil {
		return
	}

	conn.StopNASGuard(ctx)
}

func (a *AMF) ReleaseNasConnection(ctx context.Context, ue *UeContext, target *UeConn) {
	if ue == nil {
		return
	}

	conn := ue.Conn()
	if conn == nil {
		return
	}

	a.mu.Lock()
	detached := a.detachUeConnLocked(ue, target)
	a.mu.Unlock()

	if detached == nil {
		return
	}

	detached.AbortN2Setups()
	detached.AbortN2Releases()
	detached.releaseAllN2Sessions()

	ue.endKeyChainProcs()
	ue.StopProcedureTimers(ctx)

	detached.Release(ctx)
}

func (a *AMF) detachUeConnLocked(ue *UeContext, target *UeConn) *UeConn {
	cur := ue.active.Load()
	if cur == nil {
		return nil
	}

	if target != nil && cur != target {
		return nil
	}

	if cur.ue.Load() == ue {
		cur.ue.Store(nil)
	}

	ue.active.Store(nil)

	return cur
}

func (ue *UeContext) SuspendRegistration(ctx context.Context) {
	conn := ue.Conn()

	log := conn.Log(ctx)
	if conn == nil {
		log = log.With(logger.SUPI(ue.Supi().String()))
	} else {
		conn.Release(ctx)
	}

	ue.endKeyChainProcs()
	ue.PagingFailed(ctx, models.N1N2FailureCauseUnspecified)

	ue.mu.Lock()

	ue.transitionToLocked(ctx, Registered)

	ue.mu.Unlock()

	log.Debug("registration attempt abandoned on a transient failure; UE context and PDU sessions retained")
}

func (ue *UeContext) Deregister(ctx context.Context, release models.SessionReleaseRequest) {
	if conn := ue.Conn(); conn != nil {
		conn.Release(ctx)
	}

	ue.endKeyChainProcs()
	ue.PagingFailed(ctx, models.N1N2FailureCauseUnspecified)

	ue.deactivateSMS()

	ue.mu.Lock()

	ue.transitionToLocked(ctx, Deregistered)

	release = release.WithLocation(ue.Location)

	smContextRefs := make([]string, 0, len(ue.SmContextList))
	for _, smContext := range ue.SmContextList {
		smContextRefs = append(smContextRefs, smContext.Ref)
	}

	ue.SmContextList = make(map[uint8]*SmContext)
	ue.mu.Unlock()

	ue.active.Load().AbortN2Releases()
	ue.active.Load().releaseAllN2Sessions()

	if ue.smf != nil {
		for _, smContextRef := range smContextRefs {
			err := ue.smf.ReleaseSmContext(ctx, smContextRef, release)
			if err != nil {
				logger.From(ctx, logger.AmfLog).Error("Release SmContext Error", zap.Error(err))
			}
		}
	}

	logger.From(ctx, logger.AmfLog).Info("UE deregistered", logger.RAT(metrics.RAT5G))
}

func (ue *UeContext) deactivateSmContexts(ctx context.Context, ueConn *UeConn) {
	if ue == nil || ue.smf == nil {
		return
	}

	for _, ref := range ue.SmContextRefs() {
		if err := ue.smf.DeactivateSmContext(ctx, ref.Ref, ueConn.N2SessionInactive(ref.PduSessionID)); err != nil {
			logger.From(ctx, logger.AmfLog).Warn("failed to deactivate SM context for paging", zap.Error(err), logger.PDUSessionID(ref.PduSessionID))
		}
	}
}

func (ue *UeContext) startNetworkDeregistration(release models.SessionReleaseRequest) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.networkDeregistration = &release
}

func (ue *UeContext) NetworkDeregistrationOr(fallback models.SessionReleaseRequest) models.SessionReleaseRequest {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if ue.networkDeregistration == nil || ue.state != DeregistrationInitiated {
		return fallback
	}

	return *ue.networkDeregistration
}

func (ue *UeContext) releaseSmContexts(ctx context.Context, release models.SessionReleaseRequest) {
	ue.mu.Lock()

	release = release.WithLocation(ue.Location)

	smContextRefs := make([]string, 0, len(ue.SmContextList))
	for _, smContext := range ue.SmContextList {
		smContextRefs = append(smContextRefs, smContext.Ref)
	}

	ue.SmContextList = make(map[uint8]*SmContext)
	ue.mu.Unlock()

	ue.active.Load().AbortN2Releases()
	ue.active.Load().releaseAllN2Sessions()

	if ue.smf == nil {
		return
	}

	for _, smContextRef := range smContextRefs {
		err := ue.smf.ReleaseSmContext(ctx, smContextRef, release)
		if err != nil {
			logger.From(ctx, logger.AmfLog).Error("Release SmContext Error", zap.Error(err))
		}
	}
}

func (ue *UeContext) GetUserLocation() models.UserLocation {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.Location
}

func (ue *UeContext) IsUserLocationEmpty() bool {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	loc := ue.Location

	return loc.EutraLocation == nil &&
		loc.NrLocation == nil &&
		loc.N3gaLocation == nil
}

func (ue *UeContext) DeleteSmContextRef(pduSessionID uint8, ref string) bool {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	sc, ok := ue.SmContextList[pduSessionID]
	if !ok || sc.Ref != ref {
		return false
	}

	delete(ue.SmContextList, pduSessionID)
	ue.active.Load().SetN2SessionInactive(pduSessionID)

	return true
}
