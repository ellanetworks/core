// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package s1enb

import (
	"encoding/binary"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/tester/logger"
	"github.com/ellanetworks/core/internal/util/ueauth"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/eps"
	"github.com/ellanetworks/core/s1ap"
	"go.uber.org/zap"
)

const fcKASMEPrimeIdle = "73"

type IdleMobilityFrom5GS struct {
	KAMF             []byte
	KNASInt          [16]byte
	NIA              uint8
	UplinkNASCount   nas.Count
	DownlinkNASCount nas.Count
	EPSCiphering     uint8
	EPSIntegrity     uint8
	EKSI             uint8
}

func (ue *UE) InstallMappedSecurityContextForIdleMobility(in IdleMobilityFrom5GS) error {
	if len(in.KAMF) != 32 {
		return fmt.Errorf("s1enb: K_AMF is %d octets, want 32", len(in.KAMF))
	}

	p0 := make([]byte, 4)
	binary.BigEndian.PutUint32(p0, in.UplinkNASCount.Value())

	kasme, err := ueauth.GetKDFValue(in.KAMF, fcKASMEPrimeIdle, p0, ueauth.KDFLen(p0))
	if err != nil {
		return fmt.Errorf("s1enb: derive K'ASME: %w", err)
	}

	ue.kasme = kasme
	ue.eea, ue.eia = in.EPSCiphering, in.EPSIntegrity
	ue.eksi = in.EKSI

	if err := ue.deriveNASKeys(); err != nil {
		return err
	}

	ue.ulCount = in.UplinkNASCount.Next().SQN()
	ue.dlCount.seed(in.DownlinkNASCount)

	return nil
}

type IdleTrackingAreaUpdateOpts struct {
	GUTI         eps.GUTI
	UpdateType   eps.EPSUpdateType
	ActiveFlag   bool
	BearerStatus *nas.EPSBearerContextStatus
	Security     IdleMobilityFrom5GS
}

func (ue *UE) BuildIdleTrackingAreaUpdate(opts IdleTrackingAreaUpdateOpts) ([]byte, error) {
	gutiType := eps.GUTITypeNative

	plain, err := (&eps.TrackingAreaUpdateRequest{
		EPSUpdateType:          opts.UpdateType,
		ActiveFlag:             opts.ActiveFlag,
		NASKeySetIdentifier:    nas.KeySetIdentifier{Value: opts.Security.EKSI},
		OldGUTI:                eps.GUTIIdentity(opts.GUTI),
		OldGUTIType:            &gutiType,
		UEStatus:               &eps.UEStatus{S1ModeReg: true, N1ModeReg: true},
		EPSBearerContextStatus: opts.BearerStatus,
		UENetworkCapability:    ue.advertise(ue.interworkingNetworkCapability(), ue.msNetCap),
		MSNetworkCapability:    ue.msNetCap,
		Unrecognized:           ue.interworkingExtraIEs(),
	}).MarshalBinary()
	if err != nil {
		return nil, fmt.Errorf("s1enb: build Tracking Area Update Request: %w", err)
	}

	sc, err := nas.NewSecurityContext(nas.SecurityContextOptions{
		Integrity:          nas.IntegrityAlgorithm(opts.Security.NIA),
		IntegrityKey:       opts.Security.KNASInt,
		Ciphering:          nas.CipheringNull,
		AllowNullIntegrity: nas.IntegrityAlgorithm(opts.Security.NIA) == nas.IntegrityNull,
	})
	if err != nil {
		return nil, fmt.Errorf("s1enb: build the 5G NAS security context: %w", err)
	}

	count := opts.Security.UplinkNASCount

	mac, err := sc.MAC(append([]byte{count.SQN()}, plain...), count, nas.Bearer3GPP, nas.DirectionUplink)
	if err != nil {
		return nil, fmt.Errorf("s1enb: MAC the Tracking Area Update Request: %w", err)
	}

	wire, err := (&eps.SecurityProtectedMessage{
		SecurityHeaderType: eps.SHTIntegrityProtected,
		MAC:                mac,
		SequenceNumber:     count.SQN(),
		UnverifiedPayload:  plain,
	}).MarshalBinary()
	if err != nil {
		return nil, fmt.Errorf("s1enb: frame the Tracking Area Update Request: %w", err)
	}

	if err := ue.InstallMappedSecurityContextForIdleMobility(opts.Security); err != nil {
		return nil, err
	}

	return wire, nil
}

func (e *ENB) TrackingAreaUpdateFrom5GS(ue *UE, opts IdleTrackingAreaUpdateOpts, timeout time.Duration) (*AttachResult, error) {
	enbUEID := e.AllocateENBUEIDFor(ue)

	wire, err := ue.BuildIdleTrackingAreaUpdate(opts)
	if err != nil {
		return nil, err
	}

	if err := e.SendInitialUEMessage(enbUEID, ue.trackingAreaUpdateAttempt().rrcEstablishmentCause(), wire); err != nil {
		return nil, fmt.Errorf("s1enb: send the Tracking Area Update Request: %w", err)
	}

	if !opts.ActiveFlag {
		return e.idleTrackingAreaUpdateReturningToIdle(ue, enbUEID, timeout)
	}

	icsFrame, err := e.WaitForMessage(enbUEID, Initiating, s1ap.ProcInitialContextSetup, timeout)
	if err != nil {
		return nil, fmt.Errorf("s1enb: await Initial Context Setup Request: %w", err)
	}

	ics, err := s1ap.ParseInitialContextSetupRequest(icsFrame.Value)
	if err != nil {
		return nil, fmt.Errorf("s1enb: parse Initial Context Setup Request: %w", err)
	}

	if len(ics.ERABToBeSetup) == 0 {
		return nil, fmt.Errorf("s1enb: initial context setup request without an E-RAB")
	}

	erab := ics.ERABToBeSetup[0]

	upf, err := e.selectUpfAddr(erab.TransportLayerAddress)
	if err != nil {
		return nil, err
	}

	dlTEID := e.allocTEID()

	if err := e.sendInitialContextSetupResponse(ics, enbUEID, dlTEID); err != nil {
		return nil, err
	}

	acceptPlain, err := ue.unprotectDownlink([]byte(erab.NASPDU))
	if err != nil {
		return nil, fmt.Errorf("s1enb: unprotect Tracking Area Update Accept: %w", err)
	}

	accept, err := expectDownlink[*eps.TrackingAreaUpdateAccept](acceptPlain)
	if err != nil {
		return nil, fmt.Errorf("s1enb: await Tracking Area Update Accept: %w", err)
	}

	mmeUEID := int64(ics.MMEUES1APID)

	complete, err := ue.buildTrackingAreaUpdateComplete()
	if err != nil {
		return nil, err
	}

	if err := e.SendUplinkNASTransport(mmeUEID, enbUEID, complete); err != nil {
		return nil, fmt.Errorf("s1enb: send Tracking Area Update Complete: %w", err)
	}

	logger.GnbLogger.Debug("Tracking area update from 5GS complete",
		zap.String("imsi", ue.IMSI), zap.Int64("mme_ue_s1ap_id", mmeUEID), zap.Int64("enb_ue_s1ap_id", enbUEID))

	return &AttachResult{
		MMEUES1APID:  mmeUEID,
		ENBUES1APID:  enbUEID,
		ERABID:       erab.ERABID,
		GUTI:         accept.GUTI,
		UpfAddress:   upf.Unmap().String(),
		ULTEID:       uint32(erab.GTPTEID),
		DLTEID:       dlTEID,
		BearerStatus: accept.EPSBearerContextStatus,
		EMMCause:     accept.Cause,
	}, nil
}

func (e *ENB) idleTrackingAreaUpdateReturningToIdle(ue *UE, enbUEID int64, timeout time.Duration) (*AttachResult, error) {
	mmeUEID, accept, err := e.acceptIdleTrackingAreaUpdate(ue, enbUEID, timeout)
	if err != nil {
		return nil, err
	}

	logger.GnbLogger.Debug("Tracking area update from 5GS complete, UE returned to idle",
		zap.String("imsi", ue.IMSI), zap.Int64("mme_ue_s1ap_id", mmeUEID), zap.Int64("enb_ue_s1ap_id", enbUEID))

	return &AttachResult{
		MMEUES1APID:  mmeUEID,
		ENBUES1APID:  enbUEID,
		GUTI:         accept.GUTI,
		BearerStatus: accept.EPSBearerContextStatus,
		EMMCause:     accept.Cause,
	}, nil
}

func (e *ENB) acceptIdleTrackingAreaUpdate(ue *UE, enbUEID int64, timeout time.Duration) (int64, *eps.TrackingAreaUpdateAccept, error) {
	mmeUEID, acceptPlain, err := e.awaitDownlinkNAS(ue, enbUEID, eps.MsgTrackingAreaUpdateAccept, timeout)
	if err != nil {
		return 0, nil, fmt.Errorf("s1enb: await Tracking Area Update Accept: %w", err)
	}

	accept, err := expectDownlink[*eps.TrackingAreaUpdateAccept](acceptPlain)
	if err != nil {
		return 0, nil, fmt.Errorf("s1enb: parse Tracking Area Update Accept: %w", err)
	}

	complete, err := ue.buildTrackingAreaUpdateComplete()
	if err != nil {
		return 0, nil, err
	}

	if err := e.SendUplinkNASTransport(mmeUEID, enbUEID, complete); err != nil {
		return 0, nil, fmt.Errorf("s1enb: send Tracking Area Update Complete: %w", err)
	}

	if err := e.completeContextRelease(enbUEID, timeout); err != nil {
		return 0, nil, fmt.Errorf("s1enb: release the UE back to ECM-IDLE: %w", err)
	}

	return mmeUEID, accept, nil
}

func (ue *UE) BuildTrackingAreaUpdateForContainer(guti eps.GUTI, status *nas.EPSBearerContextStatus) ([]byte, error) {
	gutiType := eps.GUTITypeNative

	plain, err := (&eps.TrackingAreaUpdateRequest{
		EPSUpdateType:          eps.EPSUpdateTypeTA,
		NASKeySetIdentifier:    nas.KeySetIdentifier{Value: ue.eksi},
		OldGUTI:                eps.GUTIIdentity(guti),
		OldGUTIType:            &gutiType,
		UEStatus:               &eps.UEStatus{S1ModeReg: true},
		EPSBearerContextStatus: status,
		UENetworkCapability:    ue.advertise(eps.UENetworkCapability{EEA: ue.netCapEEA, EIA: ue.netCapEIA}, nil),
	}).MarshalBinary()
	if err != nil {
		return nil, fmt.Errorf("s1enb: build the enclosed Tracking Area Update Request: %w", err)
	}

	wire, err := eps.Protect(plain, eps.SHTIntegrityProtected,
		nas.MakeCount(0, ue.ulCount), nas.DirectionUplink, ue.sc)
	if err != nil {
		return nil, fmt.Errorf("s1enb: protect the enclosed Tracking Area Update Request: %w", err)
	}

	ue.ulCount++

	return wire, nil
}

func (ue *UE) MappedContextForIdleMobility() MappedFromEPSIdle {
	var kasme [32]byte

	copy(kasme[:], ue.kasme)

	return MappedFromEPSIdle{
		KASME:          kasme,
		UplinkNASCount: nas.MakeCount(0, ue.ulCount-1),
		EKSI:           ue.eksi,
	}
}

type MappedFromEPSIdle struct {
	KASME          [32]byte
	UplinkNASCount nas.Count
	EKSI           uint8
}
