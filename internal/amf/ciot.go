// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
	"go.uber.org/zap"
)

type CIoT struct {
	ControlPlane bool
	N3Data       bool
}

func DecideCIoT(gmm *fgs.GMMCapability, update *fgs.UpdateType5GS, eutra bool) CIoT {
	if gmm == nil {
		return CIoT{N3Data: true}
	}

	preferControlPlane := update != nil && update.PNBCIoT5GS == fgs.CIoTControlPlane

	return CIoT{
		ControlPlane: eutra && gmm.CPCIoT && (preferControlPlane || !gmm.N3Data),
		N3Data:       gmm.N3Data,
	}
}

func (ue *UeContext) UpdateCIoT(update *fgs.UpdateType5GS) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	eutra := ue.Location.EutraLocation != nil
	c := DecideCIoT(ue.gmmCapability, update, eutra)

	if len(ue.SmContextList) > 0 {
		controlPlaneOnly := false

		for _, sc := range ue.SmContextList {
			controlPlaneOnly = controlPlaneOnly || sc.ControlPlane
		}

		c.ControlPlane = eutra && ue.gmmCapability != nil && ue.gmmCapability.CPCIoT && controlPlaneOnly
	}

	ue.ciot = c
}

func (ue *UeContext) SetSmContextControlPlane(pduSessionID uint8, controlPlane bool) {
	ue.mu.Lock()
	defer ue.mu.Unlock()

	if sc, ok := ue.SmContextList[pduSessionID]; ok {
		sc.ControlPlane = controlPlane
	}
}

func (amf *AMF) ReleaseInapplicableControlPlaneSessions(ctx context.Context, ue *UeContext) {
	if ue.CIoT().ControlPlane {
		return
	}

	for _, ref := range ue.SmContextRefs() {
		if !ref.ControlPlane {
			continue
		}

		logger.From(ctx, logger.AmfLog).Info("control plane CIoT no longer applies to a control plane only PDU session; releasing it",
			logger.SUPI(ue.Supi().String()), logger.PDUSessionID(ref.PduSessionID))

		if err := amf.Session.ReleaseForReactivation(ctx, ref.Ref); err != nil {
			logger.From(ctx, logger.AmfLog).Warn("failed to release a control plane only PDU session", logger.PDUSessionID(ref.PduSessionID), zap.Error(err))
		}
	}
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

func (amf *AMF) ControlPlaneOnly(supi etsi.SUPI) bool {
	ue, ok := amf.LookupUeBySupi(supi)

	return ok && ue.CIoT().ControlPlane
}

func (amf *AMF) PageForControlPlaneData(ctx context.Context, supi etsi.SUPI, pduSessionID uint8) error {
	ue, ok := amf.LookupUeBySupi(supi)
	if !ok {
		return fmt.Errorf("ue context not found")
	}

	req := &MTRequest{Req: models.N1N2MessageTransferRequest{N1Class: models.N1ClassSM, PduSessionID: pduSessionID}, Signalling: true}

	if conn := ue.Conn(); conn != nil {
		if amf.ReleaseClaimed(conn) {
			if _, err := amf.holdUntilReleased(ctx, ue, conn, req); !errors.Is(err, errUEConnected) {
				return err
			}
		}

		amf.BindControlPlaneSessions(ctx, ue)

		return nil
	}

	if err := guardIdlePaging(ue); err != nil {
		return err
	}

	_, err := amf.pageIdleUE(ctx, ue, req)

	return err
}

const maxBufferedControlPlanePackets = 16

type controlPlanePacket struct {
	pduSessionID uint8
	ref          string
	packet       []byte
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

func (amf *AMF) DeliverDownlinkData(ctx context.Context, supi etsi.SUPI, pduSessionID uint8, packet []byte) error {
	ue, ok := amf.LookupUeBySupi(supi)
	if !ok {
		return fmt.Errorf("ue context not found")
	}

	sc, ok := ue.SmContextFindByPDUSessionID(pduSessionID)
	if !ok || !sc.ControlPlane {
		return fmt.Errorf("no PDU session %d for control plane data", pduSessionID)
	}

	p := controlPlanePacket{pduSessionID: pduSessionID, ref: sc.Ref, packet: packet}

	conn := ue.Conn()
	if conn != nil && !amf.ReleaseClaimed(conn) {
		amf.sendControlPlaneDownlink(ctx, conn, p)

		return nil
	}

	ue.controlPlaneDownlink.add(p)

	req := &MTRequest{Req: models.N1N2MessageTransferRequest{N1Class: models.N1ClassSM, PduSessionID: pduSessionID}, Signalling: true}

	var err error

	if conn != nil {
		_, err = amf.holdUntilReleased(ctx, ue, conn, req)
	} else if err = guardIdlePaging(ue); err == nil {
		_, err = amf.pageIdleUE(ctx, ue, req)
	}

	switch {
	case err == nil:
		return nil
	case errors.Is(err, errUEConnected):
		if conn := ue.Conn(); conn != nil {
			amf.DeliverBufferedControlPlaneData(ctx, conn)
		}

		return nil
	case ue.MTDeliveryInProgress():
		return nil
	default:
		ue.controlPlaneDownlink.take()

		return err
	}
}

func (amf *AMF) sendControlPlaneDownlink(ctx context.Context, conn *UeConn, p controlPlanePacket) {
	if conn.EDTSession && conn.releaseAfterDownlink.Load() {
		sendLastControlPlaneDownlink(ctx, conn, p)
	} else {
		SendDLNASTransport(ctx, conn, fgs.PayloadContainerTypeCIoTUserData, p.packet, fgs.PDUSessionID(p.pduSessionID), 0)
	}

	if conn.takeReleaseAfterDownlink() {
		conn.Log(ctx).Debug("releasing the NAS signalling connection after the expected downlink data",
			logger.PDUSessionID(p.pduSessionID))
		amf.ReleaseAfterControlPlaneData(ctx, conn)
	}
}

func (amf *AMF) DeliverBufferedControlPlaneData(ctx context.Context, conn *UeConn) {
	ue := conn.UeContext()
	if ue == nil {
		return
	}

	for _, p := range ue.controlPlaneDownlink.take() {
		if sc, ok := ue.SmContextFindByPDUSessionID(p.pduSessionID); !ok || !sc.ControlPlane || sc.Ref != p.ref {
			continue
		}

		amf.sendControlPlaneDownlink(ctx, conn, p)
	}
}

func (ue *UeContext) DownlinkPending() bool {
	return ue.controlPlaneDownlink.pending() || ue.PagingPending() != nil
}

func (amf *AMF) SendUplinkData(ctx context.Context, ue *UeContext, pduSessionID uint8, packet []byte) error {
	sc, ok := ue.SmContextFindByPDUSessionID(pduSessionID)
	if !ok || !sc.ControlPlane {
		return fmt.Errorf("no PDU session %d for control plane data", pduSessionID)
	}

	if err := amf.Session.SendUplinkData(ctx, sc.Ref, packet); err != nil {
		logger.From(ctx, logger.AmfLog).Debug("could not forward uplink data received over the control plane",
			logger.PDUSessionID(pduSessionID), zap.Error(err))

		return err
	}

	return nil
}

func (amf *AMF) BindControlPlaneSessions(ctx context.Context, ue *UeContext) {
	for _, sr := range ue.SmContextRefs() {
		if !sr.ControlPlane {
			continue
		}

		if err := amf.Session.BindControlPlane(ctx, sr.Ref); err != nil {
			logger.From(ctx, logger.AmfLog).Warn("could not resume control plane data for a PDU session",
				logger.PDUSessionID(sr.PduSessionID), zap.Error(err))
		}
	}
}

func (amf *AMF) ReleaseAfterControlPlaneData(ctx context.Context, conn *UeConn) {
	conn.ReleaseWithAction(ctx, UeContextN2NormalRelease, ngap.CauseNASNormalRelease.Cause())
}

func (ueConn *UeConn) SetReleaseAfterDownlink(v bool) {
	ueConn.releaseAfterDownlink.Store(v)
}

func (ueConn *UeConn) takeReleaseAfterDownlink() bool {
	return ueConn.releaseAfterDownlink.Swap(false)
}

const (
	ieiCIoTSmallDataContainer uint8 = 0x6F
	ieiNASMessageContainer    uint8 = 0x71
)

var errTruncatedContainer = errors.New("truncated container")

func decipherControlPlaneServiceRequest(plain []byte, count nas.Count, sc *nas.SecurityContext) ([]byte, error) {
	const headerLen = 4

	if len(plain) <= headerLen {
		return plain, nil
	}

	rest := plain[headerLen:]

	switch rest[0] {
	case ieiCIoTSmallDataContainer:
		if len(rest) < 2 || len(rest) < 2+int(rest[1]) {
			return nil, errTruncatedContainer
		}

		end := 2 + int(rest[1])

		value, err := sc.Cipher(slices.Clone(rest[2:end]), count, nas.Bearer3GPP, nas.DirectionUplink)
		if err != nil {
			return nil, err
		}

		out := slices.Clone(plain[:headerLen+2])
		out = append(out, value...)

		return append(out, rest[end:]...), nil
	case ieiNASMessageContainer:
		if len(rest) < 3 {
			return nil, errTruncatedContainer
		}

		end := 3 + int(binary.BigEndian.Uint16(rest[1:3]))
		if len(rest) < end {
			return nil, errTruncatedContainer
		}

		value, err := sc.Cipher(slices.Clone(rest[3:end]), count, nas.Bearer3GPP, nas.DirectionUplink)
		if err != nil {
			return nil, err
		}

		return append(slices.Clone(plain[:headerLen]), value...), nil
	}

	return plain, nil
}

func sendLastControlPlaneDownlink(ctx context.Context, conn *UeConn, p controlPlanePacket) {
	ue := conn.UeContext()
	if ue == nil {
		return
	}

	psi := fgs.PDUSessionID(p.pduSessionID)

	plain, err := BuildDLNASTransport(fgs.PayloadContainerTypeCIoTUserData, p.packet, &psi, nil, nil)
	if err != nil {
		ReportProtectFailure(ctx, ue, "nas/send_downlink_nas_transport", err)

		return
	}

	if err := ue.SendDownlinkNAS(plain, uint8(fgs.SHTIntegrityProtectedCiphered), func(wire []byte) error {
		amfInstance, radio, err := conn.sendTarget()
		if err != nil {
			return err
		}

		pkt, err := (&ngap.DownlinkNASTransport{
			AMFUENGAPID:       ngap.AMFUENGAPID(conn.AmfUeNgapID),
			RANUENGAPID:       ngap.RANUENGAPID(conn.RanUeNgapID()),
			NASPDU:            ngap.NASPDU(wire),
			CEmodeBrestricted: ceModeBOf(conn),
			EndIndication:     new(ngap.EndIndicationNoFurtherData),
		}).Marshal()
		if err != nil {
			return err
		}

		return amfInstance.SendToRadio(ctx, radio, NGAPProcedureDownlinkNASTransport, pkt)
	}); err != nil {
		ReportProtectFailure(ctx, ue, "nas/send_downlink_nas_transport", err)
	}
}

func (ueConn *UeConn) SendConnectionEstablishmentIndication(ctx context.Context, radioCapability []byte) error {
	amfInstance, conn, err := ueConn.sendTarget()
	if err != nil {
		return err
	}

	msg := &ngap.ConnectionEstablishmentIndication{
		AMFUENGAPID:       ngap.AMFUENGAPID(ueConn.AmfUeNgapID),
		RANUENGAPID:       ngap.RANUENGAPID(ueConn.RanUeNgapID()),
		UERadioCapability: ngap.UERadioCapability(radioCapability),
	}

	if ueConn.EDTSession {
		msg.EndIndication = new(ngap.EndIndicationNoFurtherData)
	}

	pkt, err := msg.Marshal()
	if err != nil {
		return fmt.Errorf("marshal Connection Establishment Indication: %w", err)
	}

	return amfInstance.SendToRadio(ctx, conn, NGAPProcedureConnectionEstablishmentIndication, pkt)
}

func ExpectSingleDownlink(conn *UeConn, rai *fgs.DownlinkDataExpected) {
	if conn != nil && rai != nil && *rai == fgs.DDXSingleDownlinkTransmission {
		conn.SetReleaseAfterDownlink(true)
	}
}

func (amf *AMF) ApplyReleaseAssistance(ctx context.Context, conn *UeConn, rai *fgs.DownlinkDataExpected, mayRelease bool) {
	if rai == nil || conn == nil {
		return
	}

	switch *rai {
	case fgs.DDXNoFurtherData:
		if mayRelease {
			amf.ReleaseAfterControlPlaneData(ctx, conn)
		}
	case fgs.DDXSingleDownlinkTransmission:
		conn.SetReleaseAfterDownlink(true)
	}
}
