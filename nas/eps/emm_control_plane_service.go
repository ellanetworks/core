// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package eps

import "github.com/ellanetworks/core/nas"

// ControlPlaneServiceType is the control plane service type value of a CONTROL
// PLANE SERVICE REQUEST (TS 24.301 §9.9.3.47).
type ControlPlaneServiceType uint8

// Control plane service type values (TS 24.301 table 9.9.3.47.1).
const (
	ControlPlaneServiceTypeMobileOriginating ControlPlaneServiceType = 0x00
	ControlPlaneServiceTypeMobileTerminating ControlPlaneServiceType = 0x01
)

var controlPlaneServiceTypeNames = map[uint8]string{
	uint8(ControlPlaneServiceTypeMobileOriginating): "mobile originating request",
	uint8(ControlPlaneServiceTypeMobileTerminating): "mobile terminating request",
}

// Name returns the value's spec description, or the empty string when the value
// is not one TS 24.301 assigns.
func (t ControlPlaneServiceType) Name() string { return controlPlaneServiceTypeNames[uint8(t)] }

func (t ControlPlaneServiceType) String() string {
	return enumString(uint8(t), controlPlaneServiceTypeNames)
}

// ControlPlaneServiceRequest is the CONTROL PLANE SERVICE REQUEST message
// (TS 24.301 §8.2.33).
type ControlPlaneServiceRequest struct {
	ControlPlaneServiceType ControlPlaneServiceType
	Active                  bool
	NASKeySetIdentifier     nas.KeySetIdentifier
	ESMMessageContainer     []byte
	NASMessageContainer     []byte
	EPSBearerContextStatus  *nas.EPSBearerContextStatus
	DeviceProperties        *bool
	UERequestType           []byte
	PagingRestriction       []byte

	Unrecognized []nas.RawIE
}

var controlPlaneServiceRequestIEs = []nas.OptionalIE{
	{IEI: ieiESMMessageContainer, Format: nas.IETLVE, Name: "ESM message container"},
	{IEI: ieiNASMessageContainer, Format: nas.IETLV, Name: "NAS message container"},
	{IEI: ieiEPSBearerContextStatus, Format: nas.IETLV, Name: "EPS bearer context status"},
	{IEI: ieiUERequestType, Format: nas.IETLV, Name: "UE request type"},
	{IEI: ieiPagingRestriction, Format: nas.IETLV, Name: "Paging restriction"},
}

// AppendBinary encodes the plain CONTROL PLANE SERVICE REQUEST message.
// The encoding is appended to b.
func (m *ControlPlaneServiceRequest) AppendBinary(b []byte) ([]byte, error) {
	w := nas.NewWriter(b)

	var o nas.OptionalWriter

	writeEMMHeader(w, MsgControlPlaneServiceRequest)
	w.U8(m.NASKeySetIdentifier.HalfOctet()<<4 | boolBit(m.Active, 3) | uint8(m.ControlPlaneServiceType)&0x07)

	if m.ESMMessageContainer != nil {
		o.TLVE(ieiESMMessageContainer, m.ESMMessageContainer)
	}

	if m.NASMessageContainer != nil {
		o.TLV(ieiNASMessageContainer, m.NASMessageContainer)
	}

	if m.EPSBearerContextStatus != nil {
		raw, err := m.EPSBearerContextStatus.MarshalBinary()
		if err != nil {
			return b, err
		}

		o.TLV(ieiEPSBearerContextStatus, raw)
	}

	if m.DeviceProperties != nil {
		o.TV1(ieiDeviceProperties, boolBit(*m.DeviceProperties, 0))
	}

	if m.UERequestType != nil {
		o.TLV(ieiUERequestType, m.UERequestType)
	}

	if m.PagingRestriction != nil {
		o.TLV(ieiPagingRestriction, m.PagingRestriction)
	}

	o.Raw(m.Unrecognized...)
	o.WriteTo(w)

	return messageResult(w, b)
}

// MarshalBinary encodes the message.
func (m *ControlPlaneServiceRequest) MarshalBinary() ([]byte, error) { return marshalMessage(m) }

// ParseControlPlaneServiceRequest decodes a plain CONTROL PLANE SERVICE REQUEST
// message.
func ParseControlPlaneServiceRequest(b []byte) (*ControlPlaneServiceRequest, error) {
	r := nas.NewReader(b)

	if err := readEMMHeader(r, MsgControlPlaneServiceRequest); err != nil {
		return nil, err
	}

	octet, err := r.U8()
	if err != nil {
		return nil, err
	}

	out := &ControlPlaneServiceRequest{
		ControlPlaneServiceType: ControlPlaneServiceType(octet & 0x07),
		Active:                  octet&0x08 != 0,
		NASKeySetIdentifier:     nas.ParseKeySetIdentifier(octet >> 4),
	}

	_unrec, err := walkOptionalIEs(r, controlPlaneServiceRequestIEs, func(iei uint8, value []byte) (bool, error) {
		switch iei {
		case ieiESMMessageContainer:
			out.ESMMessageContainer = value
		case ieiNASMessageContainer:
			out.NASMessageContainer = value
		case ieiEPSBearerContextStatus:
			status, err := nas.ParseEPSBearerContextStatus(value)
			if err != nil {
				return false, err
			}

			out.EPSBearerContextStatus = &status
		case ieiDeviceProperties:
			out.DeviceProperties = tv1Flag(value)
		case ieiUERequestType:
			out.UERequestType = value
		case ieiPagingRestriction:
			out.PagingRestriction = value
		default:
			return false, nil
		}

		return true, nil
	})
	if err != nil && !nas.SoftOnly(err) {
		return nil, err
	}

	out.Unrecognized = _unrec

	return out, err
}
