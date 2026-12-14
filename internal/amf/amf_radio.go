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
	"net"
	"sync/atomic"
	"time"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/sctp"
	"go.uber.org/zap"
)

// Radio represents one SCTP association to a gNB.
// All mutations happen on the single goroutine serving this connection.
// Do not access Radio fields from other goroutines without synchronization.
type Radio struct {
	RanID *models.GlobalRanNodeID
	Conn  NGAPWriter
	// name and supportedTAIs are written through UpdateRadioName /
	// UpdateRadioSupportedTAIs under amf.mu so a concurrent status read never sees a
	// half-written value. connectedAt is set once at construction. Guarded by amf.mu.
	name           string
	supportedTAIs  []SupportedTAI
	setupRef       string
	connectedAt    time.Time
	disconnectedAt time.Time
	lastSeen       atomic.Int64 // Unix nanoseconds; use LastSeenAt()/TouchLastSeen()
	amf            *AMF         // its registry lock (amf.mu) guards the conns index this radio's UEs live in
	address        string
	logFields      atomic.Pointer[[]zap.Field]

	advertisedCapacity   *uint8
	retryNotBefore       time.Time
	guamiUnavailableSent bool
}

func (r *Radio) LogFields() []zap.Field {
	if r == nil {
		return nil
	}

	if f := r.logFields.Load(); f != nil {
		return *f
	}

	return nil
}

func (r *Radio) Log(ctx context.Context) *zap.Logger {
	return logger.From(ctx, logger.AmfLog, r.LogFields()...)
}

func (r *Radio) refreshLogLocked() {
	fields := []zap.Field{logger.RanAddr(r.address)}
	if r.name != "" {
		fields = append(fields, logger.RadioName(r.name))
	}

	id := radioIDOf(r)
	if id != "" {
		fields = append(fields, logger.RadioID(id))
	}

	r.logFields.Store(&fields)

	if r.amf == nil {
		return
	}

	for _, ueConn := range r.amf.conns {
		if ueConn.Conn() == r.Conn {
			ueConn.bindLogFields(fields)
			ueConn.setRadio(id, r.name)
		}
	}
}

// UpdateRadioName sets a radio's RAN node name under the registry lock, so a
// concurrent status read never observes a half-written field.
func (a *AMF) UpdateRadioName(radio *Radio, name string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	radio.name = name
	radio.refreshLogLocked()
}

// UpdateRadioSupportedTAIs replaces a radio's broadcast TAI list under the registry lock.
func (a *AMF) UpdateRadioSupportedTAIs(radio *Radio, tais []SupportedTAI) {
	a.mu.Lock()
	defer a.mu.Unlock()

	radio.supportedTAIs = tais
}

// SupportedTAIList returns a snapshot of the radio's broadcast TAIs under the registry
// lock, so a caller on another goroutine never reads the live slice while an NGAP
// handler replaces it.
func (r *Radio) SupportedTAIList() []SupportedTAI {
	r.amf.mu.RLock()
	defer r.amf.mu.RUnlock()

	return append([]SupportedTAI(nil), r.supportedTAIs...)
}

// NodeName returns the radio's RAN node name under the registry lock. Must not be
// called while holding amf.mu.
func (r *Radio) NodeName() string {
	r.amf.mu.RLock()
	defer r.amf.mu.RUnlock()

	return r.name
}

// RadioNameForTest, RadioSupportedTAIsForTest and RadioConnectedAtForTest read the
// encapsulated Radio fields under the registry lock for tests in other packages that
// cannot name the unexported fields.
func (a *AMF) RadioNameForTest(r *Radio) string {
	a.mu.RLock()
	defer a.mu.RUnlock()

	return r.name
}

func (a *AMF) RadioSupportedTAIsForTest(r *Radio) []SupportedTAI {
	a.mu.RLock()
	defer a.mu.RUnlock()

	return r.supportedTAIs
}

func (a *AMF) RadioConnectedAtForTest(r *Radio) time.Time {
	a.mu.RLock()
	defer a.mu.RUnlock()

	return r.connectedAt
}

type SupportedTAI struct {
	Tai        models.Tai
	SNssaiList []models.Snssai
	NBIoT      bool
}

// radioFor returns the Radio serving a connection, or nil when none is tracked.
// For metadata/status/rare paths — a UE's send path uses ueConn.conn directly.
func (a *AMF) radioFor(conn NGAPWriter) *Radio {
	a.mu.RLock()
	defer a.mu.RUnlock()

	radio, _ := a.reg.Radio(conn)

	return radio
}

// radioIdentityByConn returns the node name, the ref and the radio's own ID for a
// connection, or "" for each one the radio has not given yet. An NG Setup outcome
// carries the ref of the NG Setup Request it answers.
func (a *AMF) radioIdentityByConn(conn NGAPWriter, messageType NGAPProcedure) (string, string, string) {
	a.mu.RLock()
	defer a.mu.RUnlock()

	r, ok := a.reg.Radio(conn)
	if !ok {
		return "", "", ""
	}

	id := radioIDOf(r)

	if messageType == NGAPProcedureNGSetupResponse || messageType == NGAPProcedureNGSetupFailure {
		return r.name, r.setupRef, id
	}

	return r.name, id, id
}

func (a *AMF) setSetupRef(conn NGAPWriter, ref string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if r, ok := a.reg.Radio(conn); ok {
		r.setupRef = ref
	}
}

// RadioInfo is a read-only snapshot of a connected radio, exposed for status/API so
// the live *Radio never leaves the AMF. RanNodeType is 5G-only (the NG-RAN node may
// be a gNB, ng-eNB, or N3IWF).
type RadioInfo struct {
	Name           string
	Ref            string
	ID             string
	PlmnID         *models.PlmnID
	BitLength      *int32
	Address        string
	RanNodeType    string
	Connected      bool
	ConnectedAt    time.Time
	LastSeenAt     time.Time
	DisconnectedAt time.Time
	SupportedTAIs  []SupportedTAI
}

func (r *Radio) connected() bool {
	return r.disconnectedAt.IsZero()
}

func (r *Radio) IDKey() (string, bool) {
	return models.RanNodeIDKey(r.RanID)
}

func (r *Radio) DisconnectedAt() time.Time {
	return r.disconnectedAt
}

func (r *Radio) SetDisconnectedAt(t time.Time) {
	r.disconnectedAt = t
}

func (r *Radio) info() RadioInfo {
	addr := AddrString(r.RemoteAddr())

	return RadioInfo{
		Name:           r.name,
		Ref:            r.nodeRef(),
		ID:             r.NodeID(),
		PlmnID:         r.nodePlmnID(),
		BitLength:      r.nodeBitLength(),
		Address:        addr,
		RanNodeType:    r.RanNodeTypeName(),
		Connected:      r.connected(),
		ConnectedAt:    r.connectedAt,
		LastSeenAt:     r.LastSeenAt(),
		DisconnectedAt: r.disconnectedAt,
		SupportedTAIs:  r.supportedTAIs,
	}
}

// RemoveAllUeInRan removes every RAN UE bound to radio.
func (a *AMF) RemoveAllUeInRan(ctx context.Context, radio *Radio) {
	a.mu.RLock()

	ues := make([]*UeConn, 0)

	for _, ueConn := range a.conns {
		if ueConn.Conn() == radio.Conn {
			ues = append(ues, ueConn)
		}
	}

	a.mu.RUnlock()

	for _, ueConn := range ues {
		applyStatefulNasCleanup(ctx, a, ueConn)

		err := a.RemoveUeConn(ctx, ueConn)
		if err != nil {
			logger.AmfLog.Error("error removing ran ue", zap.Error(err))
		}
	}
}

// RemoveUe applies the post-NAS-connection-loss GMM cleanup and removes one RAN UE
// (a partial NG Reset). It applies the same per-UE handling as RemoveAllUeInRan, so a
// partial and a whole reset leave a registered UE in the same idle-supervised state.
func (a *AMF) RemoveUe(ctx context.Context, ueConn *UeConn) error {
	applyStatefulNasCleanup(ctx, a, ueConn)

	return a.RemoveUeConn(ctx, ueConn)
}

// applyStatefulNasCleanup runs the GMM state-machine cleanup that follows
// NAS connection loss: mid-registration UEs are aborted (TS 24.501); registered
// UEs deactivate the user plane so the UPF stops sending downlink toward the lost
// RAN and buffers it for paging (TS 23.501 §5.3.3.2.4), then start the mobile
// reachable timer.
func applyStatefulNasCleanup(ctx context.Context, amf *AMF, ueConn *UeConn) {
	ue := lockConnOwner(ueConn)
	if ue == nil {
		return
	}

	defer ue.connMu.Unlock()

	if !amf.servesUe(ue, ueConn) {
		return
	}

	switch ue.State() {
	case Registered:
		ue.deactivateSmContexts(ctx, ueConn)
		amf.StartMobileReachable(ue, ueConn)
	case RegistrationInitiated, DeregistrationInitiated:
		ue.Deregister(ctx, ue.NetworkDeregistrationOr(models.ReleaseFor(models.ReleaseRegistrationFailure)))
	}
}

func (a *AMF) FindUEByRanUeNgapID(radio *Radio, ranUeNgapID models.RanUeNgapID) *UeConn {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if matches := a.connsByRanLocked(radio.Conn, ranUeNgapID); len(matches) > 0 {
		return matches[0]
	}

	return nil
}

func (a *AMF) ConnsByRanUeNgapID(radio *Radio, ranUeNgapID models.RanUeNgapID) []*UeConn {
	a.mu.RLock()
	defer a.mu.RUnlock()

	return a.connsByRanLocked(radio.Conn, ranUeNgapID)
}

// UpdateUERanNgapID records the RAN UE NGAP ID the target gNB assigned to a UE in
// HandoverRequestAcknowledge.
func (a *AMF) UpdateUERanNgapID(ueConn *UeConn, newRanUeNgapID models.RanUeNgapID) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.unindexConnLocked(ueConn)
	ueConn.setRanUeNgapID(newRanUeNgapID)
	a.indexConnLocked(ueConn)
	ueConn.refreshLog()
}

func (a *AMF) FindUEByAmfUeNgapID(radio *Radio, amfUeNgapID models.AmfUeNgapID) *UeConn {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if ueConn := a.conns[int64(amfUeNgapID)]; ueConn != nil && ueConn.Conn() == radio.Conn {
		return ueConn
	}

	return nil
}

func (r *Radio) TouchLastSeen() {
	r.lastSeen.Store(time.Now().UnixNano())
}

// LastSeenAt returns the last-seen timestamp. Safe for concurrent use.
func (r *Radio) LastSeenAt() time.Time {
	ns := r.lastSeen.Load()
	if ns == 0 {
		return time.Time{}
	}

	return time.Unix(0, ns)
}

// SetLastSeenAt sets the last-seen timestamp. Safe for concurrent use.
func (r *Radio) SetLastSeenAt(t time.Time) {
	r.lastSeen.Store(t.UnixNano())
}

// RemoteAddr returns the gNB's remote address, or nil for a non-SCTP writer
// (a test double).
func (r *Radio) RemoteAddr() net.Addr {
	if conn, ok := r.Conn.(*sctp.SCTPConn); ok {
		return conn.RemoteAddr()
	}

	return nil
}

// Close closes the underlying SCTP association; a no-op for a non-SCTP writer.
func (r *Radio) Close() error {
	if conn, ok := r.Conn.(*sctp.SCTPConn); ok {
		return conn.Close()
	}

	return nil
}

// Abort tears the association down without the shutdown handshake; a no-op for a
// non-SCTP writer.
func (r *Radio) Abort() error {
	if conn, ok := r.Conn.(*sctp.SCTPConn); ok {
		return conn.Abort()
	}

	return nil
}

// NodeID returns the RAN node identifier string regardless of radio type.
func (r *Radio) NodeID() string {
	if r.RanID == nil {
		return ""
	}

	return r.RanID.NodeID()
}

func (r *Radio) nodeRef() string {
	if r.RanID == nil {
		return ""
	}

	ref, _ := r.RanID.Ref()

	return ref
}

func (r *Radio) nodePlmnID() *models.PlmnID {
	if r.RanID == nil {
		return nil
	}

	return r.RanID.PlmnID
}

func (r *Radio) nodeBitLength() *int32 {
	if r.RanID == nil || r.RanID.GNbID == nil {
		return nil
	}

	bits := r.RanID.GNbID.BitLength

	return &bits
}

func (r *Radio) RanNodeTypeName() string {
	if r.RanID == nil {
		return models.RanNodeTypeUnknown
	}

	return r.RanID.RanNodeType()
}

var (
	ErrRadioNotFound = errors.New("radio not found")
	ErrRadioOnline   = errors.New("radio is online")
)

const (
	DefaultRadioOfflineTTL  = 24 * time.Hour
	DefaultMaxOfflineRadios = 100
)
