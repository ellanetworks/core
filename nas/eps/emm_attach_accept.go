// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package eps

import (
	"bytes"
	"fmt"

	"github.com/ellanetworks/core/nas"
)

// EPS attach result values (TS 24.301).
const (
	AttachResultEPS      AttachResult = 1
	AttachResultCombined AttachResult = 2
)

// AttachAccept is the ATTACH ACCEPT message (TS 24.301).
type AttachAccept struct {
	EPSAttachResult     AttachResult
	T3412               nas.GPRSTimer2
	TAIList             TAIList
	ESMMessageContainer []byte
	GUTI                *EPSMobileIdentity // assigned GUTI (IEI 0x50), when present
	Cause               *EMMCause          // EMM cause (IEI 0x53), when present
	// EPS network feature support (IEI 0x64), when present (TS 24.301).
	NetworkFeatureSupport *NetworkFeatureSupport
	NonEPSServices
	PowerSavingGrant

	// Unrecognized carries the optional information elements this message does
	// not model, so they survive decoding and re-encode unchanged.
	Unrecognized []nas.RawIE
}

// attachAcceptIEs are the full-octet optional IEs of an ATTACH ACCEPT
// (TS 24.301 table 8.2.1.1) the walker must delimit: the assigned GUTI, the
// location area identification, the MS identity, the EMM cause, the T3402 and
// T3423 values, and the EPS network feature support. The additional update
// result and SMS services status are type-1 IEs, delimited generically.
var attachAcceptIEs = []nas.OptionalIE{
	{IEI: ieiGUTI, Format: nas.IETLV, Name: "GUTI"},
	{IEI: ieiLocationAreaID, Format: nas.IETV3, Len: 5, Name: "Location area identification"},
	{IEI: ieiMSIdentity, Format: nas.IETLV, Name: "MS identity"},
	{IEI: ieiEMMCause, Format: nas.IETV3, Len: 1, Name: "EMM cause"},
	{IEI: ieiT3402ValueAccept, Format: nas.IETV3, Len: 1, Name: "T3402 value"},
	{IEI: ieiT3423Value, Format: nas.IETV3, Len: 1, Name: "T3423 value"},
	{IEI: ieiNetworkFeatureSupport, Format: nas.IETLV, Name: "Network feature support"},
	{IEI: ieiT3412ExtendedValue, Format: nas.IETLV, Name: "T3412 extended value"},
	{IEI: ieiT3324Value, Format: nas.IETLV, Name: "T3324 value"},
	{IEI: ieiExtendedDRXParameters, Format: nas.IETLV, Name: "Extended DRX parameters"},
	{IEI: ieiDRXParameterNBS1Mode, Format: nas.IETLV, Name: "Negotiated DRX parameter in NB-S1 mode"},
}

// NetworkFeatureSupport is the EPS network feature support IE (TS 24.301 §9.9.3.12A).
type NetworkFeatureSupport struct {
	IMSVoPS      bool  // IMS voice over PS session in S1 mode (octet 3, bit 1)
	EMCBS        bool  // emergency bearer services in S1 mode (octet 3, bit 2)
	EPCLCS       bool  // location services via EPC (octet 3, bit 3)
	CSLCS        uint8 // location services via the CS domain (octet 3, bits 4-5)
	ESRPS        bool  // EXTENDED SERVICE REQUEST for packet services (octet 3, bit 6)
	ERwoPDN      bool  // attach without PDN connectivity (octet 3, bit 7)
	CPCIoT       bool  // control plane CIoT EPS optimisation (octet 3, bit 8)
	UPCIoT       bool
	S1UData      bool
	HCCPCIoT     bool
	EPCO         bool
	RestrictEC   bool
	RestrictDCNR bool
	IWKN26       bool
	Bearers15    bool
	HasOctet4    bool
	Rest         []byte
}

// maxNetworkFeatureSupportLen is the element's longest value: TS 24.301
// §9.9.3.12A caps the element at 5 octets, two of which are its IEI and length.
// The 5GS counterpart holds one octet more (TS 24.501 §9.11.3.5).
const maxNetworkFeatureSupportLen = 3

// ParseNetworkFeatureSupport decodes an EPS network feature support IE value.
func ParseNetworkFeatureSupport(b []byte) (NetworkFeatureSupport, error) {
	if len(b) < 1 {
		return NetworkFeatureSupport{}, fmt.Errorf("nas/eps: empty EPS network feature support")
	}

	if len(b) > maxNetworkFeatureSupportLen {
		return NetworkFeatureSupport{}, fmt.Errorf(
			"nas/eps: EPS network feature support is %d octets, want at most %d", len(b), maxNetworkFeatureSupportLen)
	}

	out := NetworkFeatureSupport{
		IMSVoPS: b[0]&0x01 != 0,
		EMCBS:   b[0]>>1&0x01 != 0,
		EPCLCS:  b[0]>>2&0x01 != 0,
		CSLCS:   b[0] >> 3 & 0x03,
		ESRPS:   b[0]>>5&0x01 != 0,
		ERwoPDN: b[0]>>6&0x01 != 0,
		CPCIoT:  b[0]>>7&0x01 != 0,
	}

	if len(b) > 1 {
		out.HasOctet4 = true
		out.UPCIoT = b[1]&0x01 != 0
		out.S1UData = b[1]>>1&0x01 != 0
		out.HCCPCIoT = b[1]>>2&0x01 != 0
		out.EPCO = b[1]>>3&0x01 != 0
		out.RestrictEC = b[1]>>4&0x01 != 0
		out.RestrictDCNR = b[1]>>5&0x01 != 0
		out.IWKN26 = b[1]>>6&0x01 != 0
		out.Bearers15 = b[1]>>7&0x01 != 0
	}

	if len(b) > 2 {
		out.Rest = bytes.Clone(b[2:])
	}

	return out, nil
}

// AppendBinary encodes the EPS network feature support IE value onto b.
func (n NetworkFeatureSupport) AppendBinary(b []byte) ([]byte, error) {
	hasOctet4 := n.HasOctet4 || n.UPCIoT || n.S1UData || n.HCCPCIoT || n.EPCO ||
		n.RestrictEC || n.RestrictDCNR || n.IWKN26 || n.Bearers15

	if len(n.Rest) > 0 && !hasOctet4 {
		return b, fmt.Errorf("nas/eps: EPS network feature support: octet 5 onwards requires octet 4")
	}

	if hasOctet4 {
		if size := 2 + len(n.Rest); size > maxNetworkFeatureSupportLen {
			return b, fmt.Errorf(
				"nas/eps: EPS network feature support value is %d octets, want at most %d", size, maxNetworkFeatureSupportLen)
		}
	}

	octet := boolBit(n.IMSVoPS, 0) | boolBit(n.EMCBS, 1) | boolBit(n.EPCLCS, 2) |
		n.CSLCS&0x03<<3 | boolBit(n.ESRPS, 5) | boolBit(n.ERwoPDN, 6) | boolBit(n.CPCIoT, 7)

	b = append(b, octet)

	if !hasOctet4 {
		return b, nil
	}

	octet4 := boolBit(n.UPCIoT, 0) | boolBit(n.S1UData, 1) | boolBit(n.HCCPCIoT, 2) | boolBit(n.EPCO, 3) |
		boolBit(n.RestrictEC, 4) | boolBit(n.RestrictDCNR, 5) | boolBit(n.IWKN26, 6) | boolBit(n.Bearers15, 7)

	return append(append(b, octet4), n.Rest...), nil
}

// MarshalBinary encodes the NetworkFeatureSupport information element value.
func (n NetworkFeatureSupport) MarshalBinary() ([]byte, error) { return n.AppendBinary(nil) }

// AppendBinary encodes the plain ATTACH ACCEPT message.
// The encoding is appended to b.
func (m *AttachAccept) AppendBinary(b []byte) ([]byte, error) {
	w := nas.NewWriter(b)

	var o nas.OptionalWriter

	writeEMMHeader(w, MsgAttachAccept)
	w.U8(uint8(m.EPSAttachResult & 0x07)) // EPS attach result | spare half octet

	timer, err := m.T3412.MarshalBinary()
	if err != nil {
		return b, err
	}

	w.Raw(timer)

	taiList, err := m.TAIList.MarshalBinary()
	if err != nil {
		return b, err
	}

	w.LV(taiList)

	w.LVE(m.ESMMessageContainer)

	if m.GUTI != nil {
		raw, err := m.GUTI.MarshalBinary()
		if err != nil {
			return b, err
		}

		o.TLV(ieiGUTI, raw)
	}

	if err := m.appendLocation(&o); err != nil {
		return b, err
	}

	if m.Cause != nil {
		o.TV3(ieiEMMCause, []byte{uint8(*m.Cause)})
	}

	if m.NetworkFeatureSupport != nil {
		raw, err := m.NetworkFeatureSupport.MarshalBinary()
		if err != nil {
			return b, err
		}

		o.TLV(ieiNetworkFeatureSupport, raw)
	}

	m.appendUpdateResult(&o)

	if err := m.appendTimers(&o); err != nil {
		return b, err
	}

	m.appendSMSStatus(&o)

	m.appendNBS1DRX(&o)

	o.Raw(m.Unrecognized...)
	o.WriteTo(w)

	return messageResult(w, b)
}

// MarshalBinary encodes the message.
func (m *AttachAccept) MarshalBinary() ([]byte, error) { return marshalMessage(m) }

// ParseAttachAccept decodes a plain ATTACH ACCEPT message.
func ParseAttachAccept(b []byte) (*AttachAccept, error) {
	r := nas.NewReader(b)

	if err := readEMMHeader(r, MsgAttachAccept); err != nil {
		return nil, err
	}

	result, err := r.U8()
	if err != nil {
		return nil, err
	}

	t3412Octet, err := r.U8()
	if err != nil {
		return nil, err
	}

	t3412, err := nas.ParseGPRSTimer2([]byte{t3412Octet})
	if err != nil {
		return nil, err
	}

	m := &AttachAccept{EPSAttachResult: AttachResult(result & 0x07), T3412: t3412}

	taiRaw, err := r.LV()
	if err != nil {
		return nil, err
	}

	if m.TAIList, err = ParseTAIList(taiRaw); err != nil {
		return nil, err
	}

	if m.ESMMessageContainer, err = r.LVE(); err != nil {
		return nil, err
	}

	_unrec, err := walkOptionalIEs(r, attachAcceptIEs, func(iei uint8, value []byte) (bool, error) {
		switch iei {
		case ieiGUTI:
			parsed, err := ParseEPSMobileIdentity(value)
			if err != nil {
				return false, err
			}

			m.GUTI = &parsed
		case ieiEMMCause:
			if len(value) == 0 {
				return false, nil
			}

			cause := EMMCause(value[0])
			m.Cause = &cause
		case ieiNetworkFeatureSupport:
			parsed, err := ParseNetworkFeatureSupport(value)
			if err != nil {
				return false, err
			}

			m.NetworkFeatureSupport = &parsed
		default:
			if ok, err := m.parseTimer(iei, value); ok || err != nil {
				return ok, err
			}

			return m.parse(iei, value)
		}

		return true, nil
	})
	if err != nil && !nas.SoftOnly(err) {
		return nil, err
	}

	m.Unrecognized = _unrec

	return m, err
}

// AttachComplete is the ATTACH COMPLETE message (TS 24.301).
type AttachComplete struct {
	ESMMessageContainer []byte

	// Unrecognized carries the optional information elements this message does
	// not model, so they survive decoding and re-encode unchanged. The spec defines none for this message, but a later release may.
	Unrecognized []nas.RawIE
}

// AppendBinary encodes the plain ATTACH COMPLETE message.
// The encoding is appended to b.
func (m *AttachComplete) AppendBinary(b []byte) ([]byte, error) {
	w := nas.NewWriter(b)

	var o nas.OptionalWriter

	writeEMMHeader(w, MsgAttachComplete)

	w.LVE(m.ESMMessageContainer)

	o.Raw(m.Unrecognized...)
	o.WriteTo(w)

	return messageResult(w, b)
}

// MarshalBinary encodes the message.
func (m *AttachComplete) MarshalBinary() ([]byte, error) { return marshalMessage(m) }

// ParseAttachComplete decodes a plain ATTACH COMPLETE message.
func ParseAttachComplete(b []byte) (*AttachComplete, error) {
	r := nas.NewReader(b)

	if err := readEMMHeader(r, MsgAttachComplete); err != nil {
		return nil, err
	}

	esm, err := r.LVE()
	if err != nil {
		return nil, err
	}

	out := &AttachComplete{ESMMessageContainer: esm}

	_unrec, err := walkOptionalIEs(r, nil, declineAll)
	if err != nil && !nas.SoftOnly(err) {
		return nil, err
	}

	out.Unrecognized = _unrec

	return out, err
}

// AttachReject is the ATTACH REJECT message (TS 24.301). Ella Core sends the
// mandatory EMM cause and, when non-zero, the optional T3402 value (§8.2.3.4) —
// the back-off before the UE retries, mirroring the 5G T3502 in REGISTRATION
// REJECT.
type AttachReject struct {
	Cause               EMMCause
	ESMMessageContainer []byte
	T3346               *nas.GPRSTimer2
	// T3402 is the GPRS timer 2 value (§9.9.3.16A); nil omits the IE.
	T3402            *nas.GPRSTimer2
	ExtendedEMMCause *ExtendedEMMCause

	// Unrecognized carries the optional information elements this message does
	// not model, so they survive decoding and re-encode unchanged.
	Unrecognized []nas.RawIE
}

var attachRejectIEs = []nas.OptionalIE{
	{IEI: ieiESMMessageContainer, Format: nas.IETLVE, Name: "ESM message container"},
	{IEI: ieiT3346Value, Format: nas.IETLV, Name: "T3346 value"},
	{IEI: ieiT3402Value, Format: nas.IETLV, Name: "T3402 value"},
	{IEI: ieiExtendedEMMCause, Format: nas.IETV1, Name: "Extended EMM cause"},
	{IEI: ieiLowerBoundTimer, Format: nas.IETLV, Name: "Lower bound timer value"},
	{IEI: ieiForbiddenTAIRoaming, Format: nas.IETLV, Name: "Forbidden TAIs for roaming"},
	{IEI: ieiForbiddenTAIRegional, Format: nas.IETLV, Name: "Forbidden TAIs for regional provision of service"},
}

// AppendBinary encodes the plain ATTACH REJECT message.
// The encoding is appended to b.
func (m *AttachReject) AppendBinary(b []byte) ([]byte, error) {
	w := nas.NewWriter(b)

	var o nas.OptionalWriter

	writeEMMHeader(w, MsgAttachReject)
	w.U8(uint8(m.Cause))

	if len(m.ESMMessageContainer) > 0 {
		o.TLVE(ieiESMMessageContainer, m.ESMMessageContainer)
	}

	if m.T3346 != nil {
		raw, err := m.T3346.MarshalBinary()
		if err != nil {
			return b, err
		}

		o.TLV(ieiT3346Value, raw)
	}

	if m.T3402 != nil {
		raw, err := m.T3402.MarshalBinary()
		if err != nil {
			return b, err
		}

		o.TLV(ieiT3402Value, raw)
	}

	if m.ExtendedEMMCause != nil {
		o.TV1(ieiExtendedEMMCause, m.ExtendedEMMCause.Nibble())
	}

	o.Raw(m.Unrecognized...)
	o.WriteTo(w)

	return messageResult(w, b)
}

// MarshalBinary encodes the message.
func (m *AttachReject) MarshalBinary() ([]byte, error) { return marshalMessage(m) }

// ParseAttachReject decodes a plain ATTACH REJECT message.
func ParseAttachReject(b []byte) (*AttachReject, error) {
	r := nas.NewReader(b)

	if err := readEMMHeader(r, MsgAttachReject); err != nil {
		return nil, err
	}

	cause, err := r.U8()
	if err != nil {
		return nil, err
	}

	m := &AttachReject{Cause: EMMCause(cause)}

	_unrec, err := walkOptionalIEs(r, attachRejectIEs, func(iei uint8, value []byte) (bool, error) {
		switch iei {
		case ieiESMMessageContainer:
			m.ESMMessageContainer = value
		case ieiT3346Value:
			timer, err := nas.ParseGPRSTimer2(value)
			if err != nil {
				return false, err
			}

			m.T3346 = &timer
		case ieiT3402Value:
			timer, err := nas.ParseGPRSTimer2(value)
			if err != nil {
				return false, err
			}

			m.T3402 = &timer
		case ieiExtendedEMMCause:
			v := tv1Value(value)
			if v == nil {
				return false, nil
			}

			c := ParseExtendedEMMCause(*v)
			m.ExtendedEMMCause = &c
		default:
			return false, nil
		}

		return true, nil
	})
	if err != nil && !nas.SoftOnly(err) {
		return nil, err
	}

	m.Unrecognized = _unrec

	return m, err
}
