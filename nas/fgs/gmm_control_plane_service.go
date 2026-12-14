// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package fgs

import "github.com/ellanetworks/core/nas"

// ControlPlaneServiceRequest is the CONTROL PLANE SERVICE REQUEST message
// (TS 24.501 §8.2.30).
type ControlPlaneServiceRequest struct {
	ControlPlaneServiceType     ControlPlaneServiceType
	NgKSI                       nas.KeySetIdentifier
	CIoTSmallDataContainer      *CIoTSmallDataContainer
	PayloadContainerType        *PayloadContainerType
	PayloadContainer            []byte
	PDUSessionID                *PDUSessionID
	PDUSessionStatus            *PSIBitmap
	ReleaseAssistanceIndication *DownlinkDataExpected
	UplinkDataStatus            *PSIBitmap
	NASMessageContainer         []byte
	AdditionalInformation       []byte
	AllowedPDUSessionStatus     *PSIBitmap
	UERequestType               []byte
	PagingRestriction           []byte

	Unrecognized []nas.RawIE
}

var controlPlaneServiceRequestIEs = []nas.OptionalIE{
	{IEI: ieiCIoTSmallDataContainer, Format: nas.IETLV, Name: "CIoT small data container"},
	{IEI: ieiPayloadContainer, Format: nas.IETLVE, Name: "Payload container"},
	{IEI: ieiPduSessionID2, Format: nas.IETV3, Len: 1, Name: "PDU session ID"},
	{IEI: ieiPDUSessionStatus, Format: nas.IETLV, Name: "PDU session status"},
	{IEI: ieiUplinkDataStatus, Format: nas.IETLV, Name: "Uplink data status"},
	{IEI: ieiNASMessageContainer, Format: nas.IETLVE, Critical: true, Name: "NAS message container"},
	{IEI: ieiAdditionalInfo, Format: nas.IETLV, Name: "Additional information"},
	{IEI: ieiAllowedPDUSessionStatus, Format: nas.IETLV, Name: "Allowed PDU session status"},
	{IEI: ieiUERequestType, Format: nas.IETLV, Name: "UE request type"},
	{IEI: ieiPagingRestriction, Format: nas.IETLV, Name: "Paging restriction"},
}

// AppendBinary encodes the plain CONTROL PLANE SERVICE REQUEST message.
// The encoding is appended to b.
func (m *ControlPlaneServiceRequest) AppendBinary(b []byte) ([]byte, error) {
	w := nas.NewWriter(b)

	var o nas.OptionalWriter

	writeGMMHeader(w, MsgControlPlaneServiceRequest)
	w.U8(m.NgKSI.HalfOctet()<<4 | uint8(m.ControlPlaneServiceType)&0x07)

	if m.CIoTSmallDataContainer != nil {
		raw, err := m.CIoTSmallDataContainer.MarshalBinary()
		if err != nil {
			return b, err
		}

		o.TLV(ieiCIoTSmallDataContainer, raw)
	}

	if m.PayloadContainerType != nil {
		o.TV1(ieiPayloadContainerType, uint8(*m.PayloadContainerType))
	}

	if m.PayloadContainer != nil {
		o.TLVE(ieiPayloadContainer, m.PayloadContainer)
	}

	if m.PDUSessionID != nil {
		o.TV3(ieiPduSessionID2, []byte{uint8(*m.PDUSessionID)})
	}

	if err := appendPSIBitmap(&o, ieiPDUSessionStatus, m.PDUSessionStatus); err != nil {
		return b, err
	}

	if m.ReleaseAssistanceIndication != nil {
		o.TV1(ieiReleaseAssistanceIndication, uint8(*m.ReleaseAssistanceIndication)&0x03)
	}

	if err := appendPSIBitmap(&o, ieiUplinkDataStatus, m.UplinkDataStatus); err != nil {
		return b, err
	}

	if m.NASMessageContainer != nil {
		o.TLVE(ieiNASMessageContainer, m.NASMessageContainer)
	}

	if m.AdditionalInformation != nil {
		o.TLV(ieiAdditionalInfo, m.AdditionalInformation)
	}

	if err := appendPSIBitmap(&o, ieiAllowedPDUSessionStatus, m.AllowedPDUSessionStatus); err != nil {
		return b, err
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

func appendPSIBitmap(o *nas.OptionalWriter, iei uint8, bitmap *PSIBitmap) error {
	if bitmap == nil {
		return nil
	}

	raw, err := bitmap.MarshalBinary()
	if err != nil {
		return err
	}

	o.TLV(iei, raw)

	return nil
}

// MarshalBinary encodes the message.
func (m *ControlPlaneServiceRequest) MarshalBinary() ([]byte, error) { return marshalMessage(m) }

// ParseControlPlaneServiceRequest decodes a plain CONTROL PLANE SERVICE REQUEST
// message.
func ParseControlPlaneServiceRequest(b []byte) (*ControlPlaneServiceRequest, error) {
	r := nas.NewReader(b)

	if err := readGMMHeader(r, MsgControlPlaneServiceRequest); err != nil {
		return nil, err
	}

	octet, err := r.U8()
	if err != nil {
		return nil, err
	}

	out := &ControlPlaneServiceRequest{
		ControlPlaneServiceType: ControlPlaneServiceType(octet & 0x07),
		NgKSI:                   nas.ParseKeySetIdentifier(octet >> 4),
	}

	_unrec, err := walkOptionalIEs(r, controlPlaneServiceRequestIEs, func(iei uint8, value []byte) (bool, error) {
		switch iei {
		case ieiCIoTSmallDataContainer:
			parsed, err := ParseCIoTSmallDataContainer(value)
			if err != nil {
				return false, err
			}

			out.CIoTSmallDataContainer = &parsed
		case ieiPayloadContainerType:
			v := tv1Value(value)
			if v == nil {
				return false, nil
			}

			pct := PayloadContainerType(*v)
			out.PayloadContainerType = &pct
		case ieiPayloadContainer:
			out.PayloadContainer = value
		case ieiPduSessionID2:
			if len(value) == 0 {
				return false, nil
			}

			psi := PDUSessionID(value[0])
			out.PDUSessionID = &psi
		case ieiReleaseAssistanceIndication:
			v := tv1Value(value)
			if v == nil {
				return false, nil
			}

			ddx := DownlinkDataExpected(*v & 0x03)
			out.ReleaseAssistanceIndication = &ddx
		case ieiNASMessageContainer:
			out.NASMessageContainer = value
		case ieiAdditionalInfo:
			out.AdditionalInformation = value
		case ieiUERequestType:
			out.UERequestType = value
		case ieiPagingRestriction:
			out.PagingRestriction = value
		default:
			return parsePSIBitmapIE(out, iei, value)
		}

		return true, nil
	})
	if err != nil && !nas.SoftOnly(err) {
		return nil, err
	}

	out.Unrecognized = _unrec

	return out, err
}

func parsePSIBitmapIE(out *ControlPlaneServiceRequest, iei uint8, value []byte) (bool, error) {
	var dst **PSIBitmap

	switch iei {
	case ieiPDUSessionStatus:
		dst = &out.PDUSessionStatus
	case ieiUplinkDataStatus:
		dst = &out.UplinkDataStatus
	case ieiAllowedPDUSessionStatus:
		dst = &out.AllowedPDUSessionStatus
	default:
		return false, nil
	}

	bitmap, err := ParsePSIBitmap(value)
	if err != nil {
		return false, err
	}

	*dst = &bitmap

	return true, nil
}
