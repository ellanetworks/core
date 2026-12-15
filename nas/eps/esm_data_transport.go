// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package eps

import "github.com/ellanetworks/core/nas"

// DownlinkDataExpected is the DDX field of the Release assistance indication
// (TS 24.301 §9.9.4.25).
type DownlinkDataExpected uint8

// Downlink data expected values (TS 24.301 table 9.9.4.25.1).
const (
	DDXNoInformation              DownlinkDataExpected = 0x00
	DDXNoFurtherData              DownlinkDataExpected = 0x01
	DDXSingleDownlinkTransmission DownlinkDataExpected = 0x02
	DDXReserved                   DownlinkDataExpected = 0x03
)

var downlinkDataExpectedNames = map[uint8]string{
	uint8(DDXNoInformation):              "No information regarding DDX is conveyed",
	uint8(DDXNoFurtherData):              "No further uplink and no further downlink data transmission subsequent to the uplink data transmission is expected",
	uint8(DDXSingleDownlinkTransmission): "Only a single downlink data transmission and no further uplink data transmission subsequent to the uplink data transmission is expected",
	uint8(DDXReserved):                   "Reserved",
}

// Name returns the value's spec description, or the empty string when the value
// is not one TS 24.301 assigns.
func (d DownlinkDataExpected) Name() string { return downlinkDataExpectedNames[uint8(d)] }

func (d DownlinkDataExpected) String() string {
	return enumString(uint8(d), downlinkDataExpectedNames)
}

// ESMDataTransport is the ESM DATA TRANSPORT message (TS 24.301 §8.3.25).
type ESMDataTransport struct {
	EPSBearerIdentity           EPSBearerIdentity
	PTI                         nas.ProcedureTransactionIdentity
	UserDataContainer           []byte
	ReleaseAssistanceIndication *DownlinkDataExpected

	Unrecognized []nas.RawIE
}

// AppendBinary encodes the ESM DATA TRANSPORT message.
// The encoding is appended to b.
func (m *ESMDataTransport) AppendBinary(b []byte) ([]byte, error) {
	w := nas.NewWriter(b)

	var o nas.OptionalWriter

	writeESMHeader(w, m.EPSBearerIdentity, m.PTI, MsgESMDataTransport)
	w.LVE(m.UserDataContainer)

	if m.ReleaseAssistanceIndication != nil {
		o.TV1(ieiReleaseAssistanceIndication, uint8(*m.ReleaseAssistanceIndication)&0x03)
	}

	o.Raw(m.Unrecognized...)
	o.WriteTo(w)

	return messageResult(w, b)
}

// MarshalBinary encodes the message.
func (m *ESMDataTransport) MarshalBinary() ([]byte, error) { return marshalMessage(m) }

// ParseESMDataTransport decodes the message.
func ParseESMDataTransport(b []byte) (*ESMDataTransport, error) {
	r := nas.NewReader(b)

	ebi, pti, err := readESMHeader(r, MsgESMDataTransport)
	if err != nil {
		return nil, err
	}

	data, err := r.LVE()
	if err != nil {
		return nil, err
	}

	out := &ESMDataTransport{EPSBearerIdentity: ebi, PTI: pti, UserDataContainer: data}

	_unrec, err := walkOptionalIEs(r, nil, func(iei uint8, value []byte) (bool, error) {
		if iei != ieiReleaseAssistanceIndication {
			return false, nil
		}

		v := tv1Value(value)
		if v == nil {
			return false, nil
		}

		ddx := DownlinkDataExpected(*v & 0x03)
		out.ReleaseAssistanceIndication = &ddx

		return true, nil
	})
	if err != nil && !nas.SoftOnly(err) {
		return nil, err
	}

	out.Unrecognized = _unrec

	return out, err
}
