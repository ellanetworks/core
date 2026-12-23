// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package smf

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/udm"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

var tracer = otel.Tracer("ella-core/smf/session")

func guardSpan(link trace.SpanContext, spanName string, timer string, attempt int32) (context.Context, trace.Span) {
	opts := []trace.SpanStartOption{
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(attribute.String("nas.guard.timer", timer)),
	}

	if attempt > 0 {
		opts = append(opts, trace.WithAttributes(attribute.Int("nas.guard.attempt", int(attempt))))
	}

	if link.IsValid() {
		opts = append(opts, trace.WithLinks(trace.Link{SpanContext: link}))
	}

	return tracer.Start(context.Background(), spanName, opts...)
}

// ErrDNNNotFound indicates that the requested data network (DNN) does not exist.
var ErrDNNNotFound = errors.New("data network not found")

// ErrDNNNotInSlice indicates that the requested slice is served, but no policy
// provides the requested DNN within it.
var ErrDNNNotInSlice = errors.New("data network not found in slice")

// ErrNoPolicyMatch indicates that no policy matches the session's slice (SST/SD)
// and DNN.
var ErrNoPolicyMatch = errors.New("no matching policy for slice and DNN")

// For a caller holding a routing context of its own — the AMF's SmContextList
// entry — this is the signal the session is gone for good, as opposed to a
// transient failure worth retrying.
var ErrSMContextNotFound = errors.New("sm context not found")

// ErrUENotReachable indicates that the UE is in CM-IDLE state and the requested
// signaling cannot be delivered over the radio. AMFCallback implementations
// must return this error (wrapping is fine) when the UE has no active RAN
// connection.
var ErrUENotReachable = errors.New("UE is in CM-IDLE state")

var ErrMobilityInProgress = fmt.Errorf("%w: temporarily rejected, mobility procedure in progress", ErrUENotReachable)

const mobilityRetryInterval = time.Second

// SessionQuerier provides read-only access to active sessions for external
// packages (API, AMF export, metrics), avoiding a package-level SMF singleton.
type SessionQuerier interface {
	GetSession(ref string) *SMContext
	SessionView(ctx context.Context, ref string) (SessionView, bool)
	SessionsByDNN(dnn string) []*SMContext
	SessionCount() int
}

type DNNStore interface {
	AllocateIP(ctx context.Context, imsi string, sessionKeyID uint8) (netip.Addr, error)
	ReleaseIP(ctx context.Context, imsi string, sessionKeyID uint8) (netip.Addr, error)
	AllocateIPv6(ctx context.Context, imsi string, sessionKeyID uint8) (netip.Addr, error)
	ReleaseIPv6(ctx context.Context, imsi string, sessionKeyID uint8) (netip.Addr, error)
	Config(ctx context.Context, snssai models.Snssai) (DataNetworkConfig, error)
}

type SubscriptionData interface {
	FramedRoutes(ctx context.Context, imsi, dnn string) ([]netip.Prefix, error)
	StaticIP(ctx context.Context, imsi, dnn string, ipv6 bool) (netip.Addr, bool, error)
	SessionManagement(ctx context.Context, imsi string) (*udm.SessionManagementSubscription, error)
	N26Allowed(ctx context.Context, imsi string) (bool, error)
}

// SessionStore is the minimal DB surface the SMF needs for session-level
// data operations (IP management, usage accounting, flow reports).
type SessionStore interface {
	ResolveDNN(ctx context.Context, dnn string) (DNNStore, error)
	IncrementDailyUsageBatch(ctx context.Context, usages []models.SubscriberUsage) error
	InsertFlowReports(ctx context.Context, reports []*models.FlowReportRequest) error
}

// UPFClient abstracts the session management interface toward the UPF.
type UPFClient interface {
	EstablishSession(ctx context.Context, req *models.EstablishRequest) (*models.EstablishResponse, error)
	ModifySession(ctx context.Context, req *models.ModifyRequest) (*models.ModifyResponse, error)
	QueryUsage(ctx context.Context, seid uint64, trigger models.UsageReportTrigger) ([]models.UsageReport, error)
	PeekUsage(ctx context.Context, seid uint64) ([]models.UsageReport, error)
	DeleteSession(ctx context.Context, seid uint64) ([]models.UsageReport, error)
	SuppressDownlinkDataNotification(ctx context.Context, seid uint64)
	ClearDownlinkDataNotification(ctx context.Context, seid uint64)
	UpdateFilters(ctx context.Context, policyID string, direction models.Direction, rules []models.FilterRule) error
	RegisterIPv6Session(ctx context.Context, reg *models.IPv6SessionRegistration) error
	UnregisterIPv6Session(ctx context.Context, ulTEID uint32) error
	InjectUplink(teid uint32, qfi uint8, s1u bool, packet []byte) error
}

// AMFCallback abstracts the SMF → AMF communication.
// This breaks the circular dependency between the SMF and AMF packages.
type AMFCallback interface {
	TransferN1(ctx context.Context, supi etsi.SUPI, n1Msg []byte, pduSessionID uint8) error
	TransferN1N2(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, snssai *models.Snssai, n1Msg, n2Msg []byte) (models.N1N2MessageTransferCause, error)
	ModifyN1N2(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, n1Msg, n2Msg []byte) error
	ReleaseSession(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, n1Msg, n2Transfer []byte) error
	ReleaseAccessResources(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, n2Transfer []byte) error
	N2TransferOrPage(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, snssai *models.Snssai, n2Msg []byte, arp *models.Arp) (models.N1N2MessageTransferCause, error)
	SMContextStatusNotifyRelease(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, ref string, n2Transfer []byte)
	AssignEPSBearerIdentity(supi etsi.SUPI, pduSessionID uint8, ref string) (uint8, error)
	ReleaseEPSBearerIdentities(supi etsi.SUPI, pduSessionID uint8, ref string, ebis []uint8)
	ExtendedNASTimers(supi etsi.SUPI) bool
	NBIoT(supi etsi.SUPI) bool
	ControlPlaneOnly(supi etsi.SUPI) bool
	PageForControlPlaneData(ctx context.Context, supi etsi.SUPI, pduSessionID uint8) error
	DeliverDownlinkData(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, packet []byte) error
}

type MMECallback interface {
	NotifyDownlinkData(ctx context.Context, imsi string, ebi uint8, cause models.DownlinkDataNotificationCause) error
	SessionDropped(ctx context.Context, imsi string, ebi uint8, ref string)
	ModifyEPSBearer(ctx context.Context, imsi string, ebi uint8, mod models.EPSBearerModification) error
	ReactivateEPSBearer(ctx context.Context, imsi string, ebi uint8, reason models.SessionReleaseReason) error
	ActivateDedicatedBearer(ctx context.Context, imsi string, req models.DedicatedBearerRequest) error
	ModifyDedicatedBearer(ctx context.Context, imsi string, ebi uint8, mod models.DedicatedBearerModification) error
	DeactivateDedicatedBearer(ctx context.Context, imsi string, ebi uint8, sgwTEID uint32) error
	DeliverDownlinkData(ctx context.Context, imsi string, ebi uint8, packet []byte) error
}

// Policy contains the QoS parameters and DNN configuration the SMF enforces for
// a session.
type Policy struct {
	PolicyID         string // DB primary key (UUID)
	Ambr             models.Ambr
	QosData          models.QosData
	RatingGroup      uint32
	DNS              net.IP
	IMS              bool
	Emergency        bool
	PCSCF            []netip.Addr
	SliceDataNetwork string
	NetworkInstance  string
	NAT              bool
	LocalSwitch      bool
	MTU              uint16
	IPv4Pool         string // IPv4 pool CIDR (may be empty if only IPv6 is configured)
	IPv6Pool         string // IPv6 prefix delegation pool CIDR (may be empty if only IPv4 is configured)
}

// SMF implements the Session Management Function.
type SMF struct {
	mu     sync.RWMutex
	pool   map[string]*SMContext // key: SMContext.Ref (unique per session instance)
	byKey  map[string]*SMContext
	bySEID map[uint64]*SMContext
	refSeq uint64 // guarded by mu; unique-Ref suffix counter

	orphanedLeases map[uint64]orphanedLease
	staleReleases  map[string]chan struct{}

	pcf PCF

	dedicatedAwaitLimit time.Duration
	store               SessionStore
	upf                 UPFClient
	amf                 AMFCallback
	mme                 MMECallback // set after construction

	subscriptions SubscriptionData
	hplmn         HPLMNClient

	seidCounter uint64 // atomic; local SEID allocation

	maxSessions uint32

	t3591 time.Duration // network-requested modification command retransmission
	t3592 time.Duration // network-requested release command retransmission

	usage          usageLedger
	usageConsumers []usageConsumer
	usageFlush     chan struct{}
	usageCancel    context.CancelFunc
	usageDone      chan struct{}

	replans sync.WaitGroup

	emergencyInactivity time.Duration
}

// maxSMProcedureRetransmissions is the number of command retransmissions before
// the SMF aborts a network-requested procedure: the command is resent on each of
// the first four T3591/T3592 expiries and the procedure is aborted on the fifth
// (TS 24.501 §6.3.2.5, §6.3.3).
const maxSMProcedureRetransmissions = 4

const networkRequestedPTI uint8 = 0

// Option configures an SMF instance.
type Option func(*SMF)

// WithT3591 overrides the network-requested modification retransmission interval.
func WithT3591(d time.Duration) Option { return func(s *SMF) { s.t3591 = d } }

func WithSubscriptions(sd SubscriptionData) Option { return func(s *SMF) { s.subscriptions = sd } }

// WithT3592 overrides the network-requested release retransmission interval.
func WithT3592(d time.Duration) Option { return func(s *SMF) { s.t3592 = d } }

// New creates a new SMF.
func New(pcf PCF, store SessionStore, upf UPFClient, amf AMFCallback, opts ...Option) *SMF {
	s := &SMF{
		pool:   make(map[string]*SMContext),
		byKey:  make(map[string]*SMContext),
		bySEID: make(map[uint64]*SMContext),
		pcf:    pcf,
		store:  store,
		upf:    upf,
		amf:    amf,
		t3591:  16 * time.Second, // TS 24.501 table 10.3.2
		t3592:  16 * time.Second, // TS 24.501 table 10.3.2

		orphanedLeases: make(map[uint64]orphanedLease),
		staleReleases:  make(map[string]chan struct{}),

		usageFlush: make(chan struct{}, 1),

		dedicatedAwaitLimit: 30 * time.Second,
		emergencyInactivity: defaultEmergencyInactivity,
	}
	s.usageConsumers = []usageConsumer{s.recordSubscriberUsage, s.recordSessionTraffic}

	for _, o := range opts {
		o(s)
	}

	return s
}

// SetUPF binds the UPF client after the SMF and dispatcher are initialized.
func (s *SMF) SetUPF(upf UPFClient) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.upf = upf
}

// SetMME registers the 4G MME so the SMF can page idle EPS UEs.
func (s *SMF) SetMME(mme MMECallback) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.mme = mme
}

func (s *SMF) AllocateSEID() uint64 {
	return atomic.AddUint64(&s.seidCounter, 1)
}

func (s *SMF) NewSession(supi etsi.SUPI, access AccessType, id SessionIdentity, dnn string, snssai *models.Snssai) (*SMContext, error) {
	return s.newSession(supi, access, id, dnn, snssai, false)
}

func (s *SMF) newSession(supi etsi.SUPI, access AccessType, id SessionIdentity, dnn string, snssai *models.Snssai, emergency bool) (*SMContext, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !id.valid() {
		return nil, fmt.Errorf("session identity %s names no session", id)
	}

	for _, key := range id.sessionKeys() {
		if held := s.byKey[canonicalName(supi, key)]; held != nil {
			return nil, fmt.Errorf("session identity %s is already held by %q", id, held.Ref)
		}
	}

	if s.atCapacityLocked() {
		return nil, ErrDatapathCapacity
	}

	s.refSeq++

	ctx := &SMContext{
		SessionIdentity: id,
		Supi:            supi,
		Access:          access,
		Dnn:             dnn,
		Snssai:          snssai,
		Emergency:       emergency,
		Ref:             fmt.Sprintf("%s#%d", canonicalName(supi, id.sessionKey()), s.refSeq),
	}

	s.pool[ctx.Ref] = ctx

	for _, key := range id.sessionKeys() {
		s.byKey[canonicalName(supi, key)] = ctx
	}

	return ctx, nil
}

// GetSession retrieves a session by its unique Ref.
func (s *SMF) GetSession(ref string) *SMContext {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.pool[ref]
}

func (s *SMF) currentSession(supi etsi.SUPI, sessionKey uint8) *SMContext {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.byKey[canonicalName(supi, sessionKey)]
}

func (s *SMF) currentPDUSession(supi etsi.SUPI, pduSessionID uint8) *SMContext {
	return s.currentSession(supi, SessionIdentity{PDUSessionID: pduSessionID}.sessionKey())
}

func (s *SMF) HasPDUSession(supi etsi.SUPI, pduSessionID uint8) bool {
	return s.currentPDUSession(supi, pduSessionID) != nil
}

func (s *SMF) HasEPSSession(supi etsi.SUPI, ebi uint8) bool {
	return s.currentEPSSession(supi, ebi) != nil
}

func (s *SMF) currentEPSSession(supi etsi.SUPI, ebi uint8) *SMContext {
	return s.currentSession(supi, SessionIdentity{EBI: ebi}.sessionKey())
}

func (s *SMF) identityHolders(supi etsi.SUPI, id SessionIdentity) []*SMContext {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var held []*SMContext

	for _, key := range id.sessionKeys() {
		if sc := s.byKey[canonicalName(supi, key)]; sc != nil && !slices.Contains(held, sc) {
			held = append(held, sc)
		}
	}

	return held
}

func (s *SMF) supersedeIdentityHolders(ctx context.Context, supi etsi.SUPI, id SessionIdentity, by AccessType) {
	for _, held := range s.identityHolders(supi, id) {
		s.handlePduSessionContextReplacement(ctx, held, by)
	}
}

func (s *SMF) dropFromPool(ctx context.Context, sc *SMContext, release models.SessionReleaseRequest) {
	s.mu.Lock()

	pooled := s.pool[sc.Ref] == sc

	s.removeLocked(sc)
	s.mu.Unlock()

	if !pooled {
		return
	}

	if release.Reason == "" && sc.release == nil {
		logger.From(ctx, logger.SmfLog).Error("session released without a release reason",
			logger.SMContextRef(sc.Ref), logger.SUPI(sc.Supi.String()))

		release = models.ReleaseFor(models.ReleaseProtocolError)
	}

	sc.commitRelease(release)

	if !sc.EstablishedAt.IsZero() {
		reason := sc.release.Reason

		recordSessionRelease(sc.Access.rat(), reason)

		logger.From(ctx, logger.SmfLog).Info("session released",
			logger.RAT(sc.Access.rat()), logger.SUPI(sc.Supi.String()), logger.DNN(sc.Dnn),
			logger.SMContextRef(sc.Ref), zap.Stringer("reason", reason))
	}

	if s.pcf != nil {
		s.pcf.TerminateAssociation(sc.Ref)
	}

	if h := sc.hplmnSubscription(); h != nil {
		h.Close()
	}

	if s.amf != nil {
		s.amf.SMContextStatusNotifyRelease(ctx, sc.Supi, sc.PDUSessionID, sc.Ref, nil)
	}
}

func (s *SMF) removeLocked(sc *SMContext) {
	delete(s.pool, sc.Ref)

	for _, seid := range sc.indexedSEIDs {
		if s.bySEID[seid] == sc {
			delete(s.bySEID, seid)
		}
	}

	sc.indexedSEIDs = nil

	for _, k := range sc.sessionKeys() {
		key := canonicalName(sc.Supi, k)
		if s.byKey[key] == sc {
			delete(s.byKey, key)
		}
	}
}

// GetSessionBySEID finds a session by its local PFCP SEID.
func (s *SMF) GetSessionBySEID(seid uint64) *SMContext {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.bySEID[seid]
}

func (s *SMF) AssignPFCPSession(sc *SMContext, seid uint64) {
	sc.Mutex.Lock()
	sc.SetPFCPSession(seid)
	sc.Mutex.Unlock()

	s.indexSEID(sc, seid)
}

func (s *SMF) indexSEID(sc *SMContext, seid uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.pool[sc.Ref] != sc {
		return
	}

	s.bySEID[seid] = sc
	sc.indexedSEIDs = append(sc.indexedSEIDs, seid)
}

// RemoveSession tears down a session's user plane, releases its addresses, and
// removes it from the pool. Caller holds the session's Mutex.
func (s *SMF) RemoveSession(ctx context.Context, ref string, cause models.SessionReleaseRequest) {
	smCtx := s.GetSession(ref)
	if smCtx == nil {
		return
	}

	_ = s.releaseUserPlaneThenAddresses(ctx, smCtx)

	s.dropFromPool(ctx, smCtx, cause)
}

func (s *SMF) SessionsByDNN(dnn string) []*SMContext {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out []*SMContext

	for _, ctx := range s.pool {
		if ctx.Dnn == dnn {
			out = append(out, ctx)
		}
	}

	return out
}

func (s *SMF) SessionCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return len(s.pool)
}

type SessionCount struct {
	Own     int
	Roaming int
}

func (c *SessionCount) add(roaming bool) {
	if roaming {
		c.Roaming++
	} else {
		c.Own++
	}
}

func (s *SMF) SessionCountByRAT() (fourG, fiveG SessionCount) {
	s.mu.RLock()
	sessions := make([]*SMContext, 0, len(s.pool))

	for _, ctx := range s.pool {
		sessions = append(sessions, ctx)
	}

	s.mu.RUnlock()

	for _, sc := range sessions {
		if sc.onEPS() {
			fourG.add(sc.visiting())
		} else {
			fiveG.add(sc.visiting())
		}
	}

	return fourG, fiveG
}

func (p *Policy) natExempt() bool {
	return !p.NAT || p.IMS
}

func (p *Policy) localSwitch() bool {
	return p.LocalSwitch || p.IMS
}
