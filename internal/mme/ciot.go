// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
	"go.uber.org/zap"
)

type CIoT struct {
	ControlPlane bool
	S1UData      bool
}

func DecideCIoT(c eps.UENetworkCapability, aut *eps.AdditionalUpdateType) CIoT {
	preferControlPlane := aut != nil && aut.PNBCIoT == eps.CIoTControlPlane

	return CIoT{
		ControlPlane: c.SupportsCPCIoT() && (preferControlPlane || !c.SupportsS1UData()),
		S1UData:      c.SupportsS1UData(),
	}
}

func (ue *UeContext) UpdateCIoT(aut *eps.AdditionalUpdateType) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	c := DecideCIoT(ue.ueNetCap, aut)

	if len(ue.Pdns) > 0 {
		controlPlaneOnly := false

		for _, p := range ue.Pdns {
			controlPlaneOnly = controlPlaneOnly || p.ControlPlaneOnly
		}

		c.ControlPlane = ue.ueNetCap.SupportsCPCIoT() && controlPlaneOnly
	}

	ue.ciot = c
}

func (ue *UeContext) SetCIoT(c CIoT) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.ciot = c
}

func (ue *UeContext) CIoT() CIoT {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	return ue.ciot
}

const maxBufferedControlPlanePackets = 16

type controlPlanePacket struct {
	ebi    uint8
	ref    string
	packet []byte
}

type controlPlaneBuffer struct {
	mu      sync.Mutex
	packets []controlPlanePacket
}

func (b *controlPlaneBuffer) add(p controlPlanePacket) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if len(b.packets) < maxBufferedControlPlanePackets {
		b.packets = append(b.packets, p)
	}
}

func (b *controlPlaneBuffer) take() []controlPlanePacket {
	b.mu.Lock()
	defer b.mu.Unlock()

	out := b.packets
	b.packets = nil

	return out
}

func (b *controlPlaneBuffer) pending() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	return len(b.packets) > 0
}

func (m *MME) DeliverDownlinkData(ctx context.Context, imsi string, ebi uint8, packet []byte) error {
	ue, ok := m.LookupUeByIMSI(imsi)
	if !ok {
		return fmt.Errorf("ue context not found")
	}

	buffer := func() {
		if p := m.LookupPDN(ue, ebi); p != nil && p.ControlPlaneOnly {
			ue.controlPlaneDownlink.add(controlPlanePacket{ebi: ebi, ref: p.SessionRef, packet: packet})
		}
	}

	if m.holdUntilReleased(ue, &MTRequest{Ebi: ebi}, buffer) {
		return nil
	}

	conn := ue.Conn()
	if conn == nil {
		buffer()

		err := m.page(ctx, ue, func() error { return ue.beginPaging(&MTRequest{Ebi: ebi}) })
		if err != nil && !errors.Is(err, errPagingSkipped) {
			ue.controlPlaneDownlink.take()

			return err
		}

		return nil
	}

	return m.sendControlPlaneDownlink(ctx, ue, conn, controlPlanePacket{ebi: ebi, packet: packet})
}

func (m *MME) sendControlPlaneDownlink(ctx context.Context, ue *UeContext, conn *UeConn, p controlPlanePacket) error {
	msg := &eps.ESMDataTransport{EPSBearerIdentity: eps.EPSBearerIdentity(p.ebi), UserDataContainer: p.packet}

	plain, err := msg.MarshalBinary()
	if err != nil {
		return err
	}

	last := conn.releaseAfterDownlink.Load()

	if err := conn.SendProtected(plain, eps.SHTIntegrityProtectedCiphered, func(wire []byte) error {
		return conn.sendDownlinkNASTransport(ctx, wire, last && conn.EDTSession)
	}); err != nil {
		return err
	}

	if conn.releaseAfterDownlink.Swap(false) {
		logger.From(ctx, logger.MmeLog).Debug("releasing the NAS signalling connection after the expected downlink data",
			zap.Uint8("ebi", p.ebi))
		m.ReleaseUEContext(ctx, ue, conn, CauseNASNormalRelease)
	}

	return nil
}

func (m *MME) DeliverBufferedControlPlaneData(ctx context.Context, ue *UeContext, conn *UeConn) {
	for _, p := range ue.controlPlaneDownlink.take() {
		if pdn := m.LookupPDN(ue, p.ebi); pdn == nil || !pdn.ControlPlaneOnly || pdn.SessionRef != p.ref {
			continue
		}

		if err := m.sendControlPlaneDownlink(ctx, ue, conn, p); err != nil {
			logger.From(ctx, logger.MmeLog).Warn("could not deliver buffered control plane data",
				zap.Uint8("ebi", p.ebi), zap.Error(err))
		}
	}
}

func (m *MME) DownlinkPending(ue *UeContext) bool {
	return ue.controlPlaneDownlink.pending() || ue.lppaBuf.pending() || ue.lppBuf.pending() || ue.PagingPending() != nil
}

func (m *MME) ControlPlanePagingDelivered(ctx context.Context, ue *UeContext) {
	req := ue.PagingPending()
	if req == nil {
		return
	}

	if p := m.LookupPDN(ue, req.Ebi); p != nil && p.ControlPlaneOnly {
		ue.PagingDelivered(ctx)
	}
}

func (c *UeConn) SetReleaseAfterDownlink(v bool) {
	c.releaseAfterDownlink.Store(v)
}

func (m *MME) BindControlPlaneSessions(ctx context.Context, ue *UeContext) {
	for _, p := range m.SnapshotPDNs(ue) {
		if !p.ControlPlaneOnly || p.SessionRef == "" {
			continue
		}

		if err := m.Session.BindControlPlane(ctx, p.SessionRef); err != nil {
			logger.From(ctx, logger.MmeLog).Warn("could not resume control plane data for a PDN connection",
				zap.Uint8("ebi", p.Ebi), zap.Error(err))
		}
	}
}

func (c *UeConn) sendDownlinkNASTransport(ctx context.Context, wire []byte, end bool) error {
	msg := &s1ap.DownlinkNASTransport{MMEUES1APID: c.MMEUES1APID, ENBUES1APID: c.ENBUES1APID(), NASPDU: s1ap.NASPDU(wire)}

	if end {
		msg.EndIndication = new(s1ap.EndIndicationNoFurtherData)
	}

	b, err := msg.Marshal()
	if err != nil {
		return fmt.Errorf("marshal Downlink NAS Transport: %w", err)
	}

	return c.SendS1AP(ctx, S1APProcedureDownlinkNASTransport, b)
}

func (c *UeConn) SendConnectionEstablishmentIndication(ctx context.Context, radioCapability []byte) error {
	if c == nil {
		return nil
	}

	mmeID, enbID := c.MMEUES1APID, c.ENBUES1APID()

	msg := &s1ap.ConnectionEstablishmentIndication{MMEUES1APID: &mmeID, ENBUES1APID: &enbID}

	if len(radioCapability) > 0 {
		msg.UERadioCapability = new(s1ap.UERadioCapability(radioCapability))
	}

	if c.EDTSession {
		msg.EndIndication = new(s1ap.EndIndicationNoFurtherData)
	}

	b, err := msg.Marshal()
	if err != nil {
		return fmt.Errorf("marshal Connection Establishment Indication: %w", err)
	}

	return c.SendS1AP(ctx, S1APProcedureConnectionEstablishmentIndication, b)
}

var errNotPartiallyCiphered = errors.New("control plane service request container not partially ciphered")

func decipherControlPlaneServiceRequest(plain []byte, sht eps.SecurityHeaderType, count nas.Count, sc *nas.SecurityContext) ([]byte, error) {
	req, err := eps.ParseControlPlaneServiceRequest(plain)
	if err != nil && !nas.SoftOnly(err) {
		return nil, err
	}

	if req.ESMMessageContainer == nil && req.NASMessageContainer == nil {
		return plain, nil
	}

	if sht != eps.SHTIntegrityProtected && sht != eps.SHTIntegrityProtectedPartiallyCiphered {
		return nil, errNotPartiallyCiphered
	}

	if req.ESMMessageContainer != nil {
		if req.ESMMessageContainer, err = sc.Cipher(req.ESMMessageContainer, count, nas.BearerEPS, nas.DirectionUplink); err != nil {
			return nil, err
		}
	}

	if req.NASMessageContainer != nil {
		if req.NASMessageContainer, err = sc.Cipher(req.NASMessageContainer, count, nas.BearerEPS, nas.DirectionUplink); err != nil {
			return nil, err
		}
	}

	return req.MarshalBinary()
}
