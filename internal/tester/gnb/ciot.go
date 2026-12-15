// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package gnb

import (
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/tester/ue"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
)

type ControlPlaneRegistrationResult struct {
	AMFUENGAPID int64
	RANUENGAPID int64
	Session     ue.PDUSessionInfo
	Accept      *fgs.RegistrationAccept
}

func (g *GnodeB) RegisterControlPlane(u *ue.UE, ranUENGAPID int64, pduSessionID uint8, timeout time.Duration) (*ControlPlaneRegistrationResult, error) {
	if err := u.SendRegistrationRequest(ranUENGAPID, uint8(fgs.RegistrationTypeInitial)); err != nil {
		return nil, fmt.Errorf("send Registration Request: %w", err)
	}

	raw, err := u.WaitForNASGMMMessage(uint8(fgs.MsgRegistrationAccept), timeout)
	if err != nil {
		return nil, fmt.Errorf("await Registration Accept: %w", err)
	}

	accept, err := fgs.ParseRegistrationAccept(raw)
	if err != nil {
		return nil, fmt.Errorf("parse Registration Accept: %w", err)
	}

	if _, err := u.WaitForNASGSMMessage(uint8(fgs.MsgPDUSessionEstablishmentAccept), timeout); err != nil {
		return nil, fmt.Errorf("await PDU Session Establishment Accept: %w", err)
	}

	session, err := u.WaitForPDUSession(pduSessionID, timeout)
	if err != nil {
		return nil, err
	}

	if _, err := u.WaitForNASGMMMessage(uint8(fgs.MsgConfigurationUpdateCommand), timeout); err != nil {
		return nil, fmt.Errorf("await Configuration Update Command: %w", err)
	}

	if _, ok := g.PDUSession(ranUENGAPID, pduSessionID); ok {
		return nil, fmt.Errorf("the gNB set up N3 resources for the control plane only PDU session %d", pduSessionID)
	}

	return &ControlPlaneRegistrationResult{
		AMFUENGAPID: g.GetAMFUENGAPID(ranUENGAPID),
		RANUENGAPID: ranUENGAPID,
		Session:     session,
		Accept:      accept,
	}, nil
}

type ControlPlaneServiceResult struct {
	AMFUENGAPID int64
	Released    bool
}

func (g *GnodeB) ControlPlaneServiceRequest(u *ue.UE, ranUENGAPID int64, opts ue.ControlPlaneServiceRequestOpts, timeout time.Duration) (*ControlPlaneServiceResult, error) {
	if err := u.SendControlPlaneServiceRequest(ranUENGAPID, opts); err != nil {
		return nil, fmt.Errorf("send Control Plane Service Request: %w", err)
	}

	noMore := opts.ServiceType != fgs.ControlPlaneServiceTypeMobileTerminating && opts.Data != nil && opts.DDX == fgs.DDXNoFurtherData

	if noMore {
		f, err := g.WaitForMessage(Initiating, ngap.ProcConnectionEstablishmentIndication, timeout)
		if err != nil {
			return nil, fmt.Errorf("await Connection Establishment Indication: %w", err)
		}

		cei, err := ngap.ParseConnectionEstablishmentIndication(f.Value)
		if err != nil {
			return nil, fmt.Errorf("parse Connection Establishment Indication: %w", err)
		}

		if int64(cei.RANUENGAPID) != ranUENGAPID {
			return nil, fmt.Errorf("connection Establishment Indication for RAN UE NGAP ID %d, want %d", cei.RANUENGAPID, ranUENGAPID)
		}

		g.UpdateNGAPIDs(ranUENGAPID, int64(cei.AMFUENGAPID))

		if err := u.WaitForRRCRelease(timeout); err != nil {
			return nil, fmt.Errorf("await release after the last uplink data: %w", err)
		}

		return &ControlPlaneServiceResult{AMFUENGAPID: int64(cei.AMFUENGAPID), Released: true}, nil
	}

	if _, err := u.WaitForNASGMMMessage(uint8(fgs.MsgServiceAccept), timeout); err != nil {
		return nil, fmt.Errorf("await Service Accept: %w", err)
	}

	return &ControlPlaneServiceResult{AMFUENGAPID: g.GetAMFUENGAPID(ranUENGAPID)}, nil
}

type DataLink struct {
	ue           *ue.UE
	pduSessionID uint8
}

func NewDataLink(u *ue.UE, pduSessionID uint8) *DataLink {
	return &DataLink{ue: u, pduSessionID: pduSessionID}
}

func (l *DataLink) SendData(packet []byte) error {
	return l.ue.SendUplinkData(l.pduSessionID, packet, nil)
}

func (l *DataLink) ReceiveData(timeout time.Duration) ([]byte, error) {
	d, err := l.ue.WaitForDownlinkData(timeout)
	if err != nil {
		return nil, err
	}

	if d.PDUSessionID != l.pduSessionID {
		return nil, fmt.Errorf("CIoT user data for PDU session %d, want %d", d.PDUSessionID, l.pduSessionID)
	}

	return d.Packet, nil
}
