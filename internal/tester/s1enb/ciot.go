// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"time"

	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
)

const ciotCapabilityBits = 1<<2 | 1<<4

func (ue *UE) RequestControlPlaneCIoT() { ue.controlPlaneCIoT = true }

func (e *ENB) awaitControlPlaneAttachAccept(ue *UE, enbUEID int64, identityRequested bool, timeout time.Duration) (*AttachResult, error) {
	mmeUEID, plain, err := e.awaitDownlinkNAS(ue, enbUEID, eps.MsgAttachAccept, timeout)
	if err != nil {
		return nil, fmt.Errorf("await Attach Accept in a Downlink NAS Transport: %w", err)
	}

	accept, err := eps.ParseAttachAccept(plain)
	if err != nil {
		return nil, fmt.Errorf("parse Attach Accept: %w", err)
	}

	attachComplete, err := ue.buildAttachComplete(accept.ESMMessageContainer)
	if err != nil {
		return nil, err
	}

	if err := e.SendUplinkNASTransport(mmeUEID, enbUEID, attachComplete); err != nil {
		return nil, err
	}

	ue.UseConnection(mmeUEID, enbUEID)

	nfs := accept.NetworkFeatureSupport

	res := &AttachResult{
		AttachResultValue: accept.EPSAttachResult,
		EMMCause:          accept.Cause,
		LAI:               accept.LAI,
		MMEUES1APID:       mmeUEID,
		ENBUES1APID:       enbUEID,
		GUTI:              accept.GUTI,
		IdentityRequested: identityRequested,
		IMSVoPS:           nfs != nil && nfs.IMSVoPS,
		EMCBS:             nfs != nil && nfs.EMCBS,
		CPCIoT:            nfs != nil && nfs.CPCIoT,
		S1UData:           nfs != nil && nfs.S1UData,
		PowerSaving:       accept.PowerSavingGrant,
		T3412:             &accept.T3412,
	}

	res.applyDefaultBearer(accept.ESMMessageContainer)

	if act, err := eps.ParseActivateDefaultEPSBearerContextRequest(accept.ESMMessageContainer); err == nil {
		res.ERABID = s1ap.ERABID(act.EPSBearerIdentity)
	}

	return res, nil
}

func (e *ENB) SendUplinkData(ue *UE, ebi uint8, packet []byte, rai *eps.DownlinkDataExpected) error {
	plain, err := (&eps.ESMDataTransport{
		EPSBearerIdentity:           eps.EPSBearerIdentity(ebi),
		UserDataContainer:           packet,
		ReleaseAssistanceIndication: rai,
	}).MarshalBinary()
	if err != nil {
		return fmt.Errorf("build ESM Data Transport: %w", err)
	}

	return ue.sendProtected(plain)
}

func (e *ENB) WaitForDownlinkData(ue *UE, timeout time.Duration) (*eps.ESMDataTransport, error) {
	deadline := time.Now().Add(timeout)

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, fmt.Errorf("s1enb: no ESM Data Transport within %s", timeout)
		}

		enbUEID := ue.enbUEID.Load()

		wire, mmeUEID, err := e.WaitForDownlinkNAS(enbUEID, remaining)
		if err != nil {
			return nil, err
		}

		plain, err := ue.unprotectDownlink(wire)
		if err != nil {
			return nil, fmt.Errorf("unprotect downlink NAS: %w", err)
		}

		msg, err := eps.ParseMessage(plain, nas.DirectionDownlink)
		if err != nil {
			return nil, fmt.Errorf("parse downlink NAS: %w", err)
		}

		if dt, ok := msg.(*eps.ESMDataTransport); ok {
			return dt, nil
		}

		if _, err := ue.dispatchUnsolicited(mmeUEID, enbUEID, plain); err != nil {
			return nil, err
		}
	}
}

type ControlPlaneServiceRequestOpts struct {
	AnsweringPage bool
	EBI           uint8
	Data          []byte
	RAI           *eps.DownlinkDataExpected
}

type ControlPlaneServiceResult struct {
	MMEUES1APID int64
	ENBUES1APID int64
	Released    bool
}

func (e *ENB) ControlPlaneServiceRequest(ue *UE, guti *eps.EPSMobileIdentity, opts ControlPlaneServiceRequestOpts, timeout time.Duration) (*ControlPlaneServiceResult, error) {
	if guti == nil {
		return nil, fmt.Errorf("s1enb: a control plane service request requires the UE's GUTI")
	}

	serviceType := eps.ControlPlaneServiceTypeMobileOriginating
	if opts.AnsweringPage {
		serviceType = eps.ControlPlaneServiceTypeMobileTerminating
	}

	wire, err := ue.buildControlPlaneServiceRequest(serviceType, opts)
	if err != nil {
		return nil, err
	}

	enbUEID := e.AllocateENBUEIDFor(ue)
	cause := serviceRequestAttempt(opts.AnsweringPage, nil).rrcEstablishmentCause()

	if err := e.SendInitialUEMessageWithSTMSI(enbUEID, guti.GUTI.MMECode, binary.BigEndian.Uint32(guti.GUTI.TMSI[:]), cause, wire); err != nil {
		return nil, err
	}

	if !opts.AnsweringPage && opts.RAI != nil && *opts.RAI == eps.DDXNoFurtherData {
		f, err := e.WaitForMessage(enbUEID, Initiating, s1ap.ProcConnectionEstablishmentIndication, timeout)
		if err != nil {
			return nil, fmt.Errorf("await Connection Establishment Indication: %w", err)
		}

		cei, err := s1ap.ParseConnectionEstablishmentIndication(f.Value)
		if err != nil {
			return nil, fmt.Errorf("parse Connection Establishment Indication: %w", err)
		}

		var mmeUEID int64
		if cei.MMEUES1APID != nil {
			mmeUEID = int64(*cei.MMEUES1APID)
		}

		if err := e.completeContextRelease(enbUEID, timeout); err != nil {
			return nil, err
		}

		return &ControlPlaneServiceResult{MMEUES1APID: mmeUEID, ENBUES1APID: enbUEID, Released: true}, nil
	}

	mmeUEID, _, err := e.awaitDownlinkNAS(ue, enbUEID, eps.MsgServiceAccept, timeout)
	if err != nil {
		return nil, fmt.Errorf("await Service Accept: %w", err)
	}

	ue.UseConnection(mmeUEID, enbUEID)

	return &ControlPlaneServiceResult{MMEUES1APID: mmeUEID, ENBUES1APID: enbUEID}, nil
}

func (ue *UE) buildControlPlaneServiceRequest(serviceType eps.ControlPlaneServiceType, opts ControlPlaneServiceRequestOpts) ([]byte, error) {
	ue.nasMu.Lock()
	defer ue.nasMu.Unlock()

	if ue.sc == nil {
		return nil, fmt.Errorf("s1enb: a control plane service request needs an EPS security context")
	}

	count := nas.MakeCount(0, ue.ulCount)

	req := &eps.ControlPlaneServiceRequest{
		ControlPlaneServiceType: serviceType,
		NASKeySetIdentifier:     nas.KeySetIdentifier{Value: ue.eksi},
	}

	if opts.Data != nil {
		esm, err := (&eps.ESMDataTransport{
			EPSBearerIdentity:           eps.EPSBearerIdentity(opts.EBI),
			UserDataContainer:           opts.Data,
			ReleaseAssistanceIndication: opts.RAI,
		}).MarshalBinary()
		if err != nil {
			return nil, fmt.Errorf("build ESM Data Transport: %w", err)
		}

		if req.ESMMessageContainer, err = ue.sc.Cipher(bytes.Clone(esm), count, nas.BearerEPS, nas.DirectionUplink); err != nil {
			return nil, fmt.Errorf("cipher the ESM message container: %w", err)
		}
	}

	plain, err := req.MarshalBinary()
	if err != nil {
		return nil, fmt.Errorf("build Control Plane Service Request: %w", err)
	}

	out, err := eps.Protect(plain, eps.SHTIntegrityProtected, count, nas.DirectionUplink, ue.sc)
	if err != nil {
		return nil, fmt.Errorf("protect Control Plane Service Request: %w", err)
	}

	if req.ESMMessageContainer != nil {
		out[0] = out[0]&0x0f | byte(eps.SHTIntegrityProtectedPartiallyCiphered)<<4
	}

	ue.ulCount++

	return out, nil
}

type DataLink struct {
	enb *ENB
	ue  *UE
	ebi uint8
}

func (e *ENB) DataLink(ue *UE, ebi uint8) *DataLink {
	return &DataLink{enb: e, ue: ue, ebi: ebi}
}

func (l *DataLink) SendData(packet []byte) error {
	return l.enb.SendUplinkData(l.ue, l.ebi, packet, nil)
}

func (l *DataLink) ReceiveData(timeout time.Duration) ([]byte, error) {
	dt, err := l.enb.WaitForDownlinkData(l.ue, timeout)
	if err != nil {
		return nil, err
	}

	if uint8(dt.EPSBearerIdentity) != l.ebi {
		return nil, fmt.Errorf("s1enb: ESM Data Transport for EPS bearer %d, want %d", dt.EPSBearerIdentity, l.ebi)
	}

	return dt.UserDataContainer, nil
}

func (e *ENB) AwaitContextRelease(enbUEID int64, timeout time.Duration) error {
	return e.completeContextRelease(enbUEID, timeout)
}
