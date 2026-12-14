// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"errors"
	"fmt"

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

var errNoNASConnection = errors.New("no NAS signalling connection")

func (m *MME) DeliverDownlinkData(ctx context.Context, imsi string, ebi uint8, packet []byte) error {
	ue, ok := m.LookupUeByIMSI(imsi)
	if !ok {
		return fmt.Errorf("ue context not found")
	}

	conn := ue.Conn()
	if conn == nil {
		return errNoNASConnection
	}

	msg := &eps.ESMDataTransport{EPSBearerIdentity: eps.EPSBearerIdentity(ebi), UserDataContainer: packet}

	plain, err := msg.MarshalBinary()
	if err != nil {
		return err
	}

	if err := conn.SendProtectedNASTransport(ctx, plain, eps.SHTIntegrityProtectedCiphered); err != nil {
		return err
	}

	if conn.releaseAfterDownlink.Swap(false) {
		logger.From(ctx, logger.MmeLog).Debug("releasing the NAS signalling connection after the expected downlink data",
			zap.Uint8("ebi", ebi))
		m.ReleaseUEContext(ctx, ue, conn, CauseNASNormalRelease)
	}

	return nil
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

func (c *UeConn) SendConnectionEstablishmentIndication(ctx context.Context) error {
	if c == nil {
		return nil
	}

	mmeID, enbID := c.MMEUES1APID, c.ENBUES1APID()

	b, err := (&s1ap.ConnectionEstablishmentIndication{MMEUES1APID: &mmeID, ENBUES1APID: &enbID}).Marshal()
	if err != nil {
		return fmt.Errorf("marshal Connection Establishment Indication: %w", err)
	}

	return c.SendS1AP(ctx, S1APProcedureConnectionEstablishmentIndication, b)
}

func decipherControlPlaneServiceRequest(plain []byte, count nas.Count, sc *nas.SecurityContext) ([]byte, error) {
	req, err := eps.ParseControlPlaneServiceRequest(plain)
	if err != nil {
		return nil, err
	}

	if req.ESMMessageContainer == nil && req.NASMessageContainer == nil {
		return plain, nil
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
