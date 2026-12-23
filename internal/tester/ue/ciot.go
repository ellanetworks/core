// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package ue

import (
	"bytes"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
)

const ieiCIoTSmallDataContainer uint8 = 0x6F

type CIoTData struct {
	PDUSessionID uint8
	Packet       []byte
}

func (ue *UE) deliverCIoTData(pduSessionID *fgs.PDUSessionID, packet []byte) error {
	if pduSessionID == nil {
		return fmt.Errorf("CIoT user data in DL NAS Transport without a PDU session ID")
	}

	ue.mu.Lock()
	defer ue.mu.Unlock()

	ue.downlinkData = append(ue.downlinkData, CIoTData{PDUSessionID: uint8(*pduSessionID), Packet: bytes.Clone(packet)})
	ue.cond.Broadcast()

	return nil
}

func (ue *UE) WaitForDownlinkData(timeout time.Duration) (CIoTData, error) {
	deadline := time.Now().Add(timeout)

	timer := time.AfterFunc(timeout, func() {
		ue.cond.Broadcast()
	})
	defer timer.Stop()

	ue.mu.Lock()
	defer ue.mu.Unlock()

	for {
		if len(ue.downlinkData) > 0 {
			d := ue.downlinkData[0]
			ue.downlinkData = ue.downlinkData[1:]

			return d, nil
		}

		if time.Now().After(deadline) {
			return CIoTData{}, fmt.Errorf("timeout waiting for CIoT user data")
		}

		ue.cond.Wait()
	}
}

func (ue *UE) SendUplinkData(pduSessionID uint8, packet []byte, rai *fgs.DownlinkDataExpected) error {
	psi := fgs.PDUSessionID(pduSessionID)

	plain, err := (&fgs.ULNASTransport{
		PayloadContainerType:        fgs.PayloadContainerTypeCIoTUserData,
		PayloadContainer:            packet,
		PDUSessionID:                &psi,
		ReleaseAssistanceIndication: rai,
	}).MarshalBinary()
	if err != nil {
		return fmt.Errorf("build UL NAS Transport for CIoT user data: %w", err)
	}

	wire, err := ue.EncodeNasPduWithSecurity(plain, uint8(fgs.SHTIntegrityProtectedCiphered))
	if err != nil {
		return fmt.Errorf("protect UL NAS Transport for CIoT user data: %w", err)
	}

	return ue.Gnb.SendUplinkNAS(wire, ue.lastAMFUENGAPID.Load(), ue.lastRANUENGAPID.Load())
}

type ControlPlaneServiceRequestOpts struct {
	ServiceType  fgs.ControlPlaneServiceType
	PDUSessionID uint8
	Data         []byte
	DDX          fgs.DownlinkDataExpected
}

func (ue *UE) SendControlPlaneServiceRequest(ranUENGAPID int64, opts ControlPlaneServiceRequestOpts) error {
	ue.smsMu.Lock()
	defer ue.smsMu.Unlock()

	sc, err := ue.securityContext()
	if err != nil {
		return err
	}

	plain, err := (&fgs.ControlPlaneServiceRequest{
		ControlPlaneServiceType: opts.ServiceType,
		NgKSI: nas.KeySetIdentifier{
			Value:  uint8(ue.UeSecurity.NgKsi.Ksi),
			Mapped: ue.UeSecurity.NgKsi.Tsc == models.ScTypeMapped,
		},
	}).MarshalBinary()
	if err != nil {
		return fmt.Errorf("build Control Plane Service Request: %w", err)
	}

	if opts.Data != nil {
		value, err := (fgs.CIoTSmallDataContainer{
			DataType:     fgs.CIoTSmallDataTypeControlPlaneUserData,
			DDX:          opts.DDX,
			PDUSessionID: fgs.PDUSessionID(opts.PDUSessionID),
			Data:         opts.Data,
		}).MarshalBinary()
		if err != nil {
			return fmt.Errorf("build CIoT small data container: %w", err)
		}

		ciphered, err := sc.Cipher(value, ue.UeSecurity.ULCount, nas.Bearer3GPP, nas.DirectionUplink)
		if err != nil {
			return fmt.Errorf("cipher the CIoT small data container: %w", err)
		}

		plain = append(plain, ieiCIoTSmallDataContainer, uint8(len(ciphered)))
		plain = append(plain, ciphered...)
	}

	wire, err := ue.EncodeNasPduWithSecurity(plain, uint8(fgs.SHTIntegrityProtected))
	if err != nil {
		return fmt.Errorf("protect Control Plane Service Request: %w", err)
	}

	var gutiIE []byte
	if ue.UeSecurity.Guti != nil {
		if gutiIE, err = ue.UeSecurity.Guti.MarshalBinary(); err != nil {
			return fmt.Errorf("could not encode 5G-GUTI: %v", err)
		}
	}

	category := accessCategoryMOData
	if opts.ServiceType == fgs.ControlPlaneServiceTypeMobileTerminating {
		category = accessCategoryMTAccess
	}

	return ue.Gnb.SendInitialUEMessage(wire, ranUENGAPID, gutiIE, ue.rrcEstablishmentCause(category))
}
