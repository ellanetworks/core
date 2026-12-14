// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package eps

import (
	"fmt"

	"github.com/ellanetworks/core/nas"
)

// UsageSetting is the UE's usage setting (TS 24.008 §10.5.5.28).
type UsageSetting uint8

// UE's usage settings (TS 24.008 §10.5.5.28).
const (
	UsageSettingVoiceCentric UsageSetting = 0
	UsageSettingDataCentric  UsageSetting = 1
)

// VoiceDomainPreference is the Voice domain preference and UE's usage setting IE value (TS 24.008 §10.5.5.28).
type VoiceDomainPreference struct {
	UsageSetting          UsageSetting
	VoiceDomainPreference uint8
	Rest                  []byte
}

// ParseVoiceDomainPreference decodes a Voice domain preference and UE's usage setting IE value.
func ParseVoiceDomainPreference(b []byte) (VoiceDomainPreference, error) {
	if len(b) < 1 {
		return VoiceDomainPreference{}, fmt.Errorf("eps: voice domain preference: want at least 1 octet, got %d", len(b))
	}

	return VoiceDomainPreference{
		UsageSetting:          UsageSetting(b[0] >> 2 & 0x01),
		VoiceDomainPreference: b[0] & 0x03,
		Rest:                  append([]byte(nil), b[1:]...),
	}, nil
}

// AppendBinary encodes the Voice domain preference and UE's usage setting IE value onto b.
func (v VoiceDomainPreference) AppendBinary(b []byte) ([]byte, error) {
	return append(append(b, uint8(v.UsageSetting&0x01)<<2|v.VoiceDomainPreference&0x03), v.Rest...), nil
}

// MarshalBinary encodes the Voice domain preference and UE's usage setting IE value.
func (v VoiceDomainPreference) MarshalBinary() ([]byte, error) { return v.AppendBinary(nil) }

// PowerSavingRequest is the UE's PSM and eDRX request in an ATTACH REQUEST or TRACKING AREA UPDATE REQUEST (TS 24.301 §5.3.11, §5.3.12).
type PowerSavingRequest struct {
	T3324         *nas.GPRSTimer2
	T3412Extended *nas.GPRSTimer3
	ExtendedDRX   *nas.ExtendedDRXParameters
	NBS1DRX       *NBS1DRXParameter
}

func (p PowerSavingRequest) appendTimers(o *nas.OptionalWriter) error {
	return appendPowerSaving(o, p.T3412Extended, p.T3324, p.ExtendedDRX, true)
}

func (p *PowerSavingRequest) parseTimer(iei uint8, value []byte) (bool, error) {
	if iei == ieiDRXParameterNBS1Mode {
		return parseNBS1DRX(value, &p.NBS1DRX)
	}

	return parsePowerSaving(iei, value, &p.T3412Extended, &p.T3324, &p.ExtendedDRX)
}

func (p PowerSavingRequest) appendNBS1DRX(o *nas.OptionalWriter) {
	appendNBS1DRX(o, p.NBS1DRX)
}

// PowerSavingGrant is the network's PSM and eDRX grant in an ATTACH ACCEPT or TRACKING AREA UPDATE ACCEPT (TS 24.301 §5.5.1.2.4, §5.5.3.2.4).
type PowerSavingGrant struct {
	T3412Extended *nas.GPRSTimer3
	T3324         *nas.GPRSTimer2
	ExtendedDRX   *nas.ExtendedDRXParameters
	NBS1DRX       *NBS1DRXParameter
}

func (p PowerSavingGrant) appendTimers(o *nas.OptionalWriter) error {
	return appendPowerSaving(o, p.T3412Extended, p.T3324, p.ExtendedDRX, false)
}

func (p *PowerSavingGrant) parseTimer(iei uint8, value []byte) (bool, error) {
	if iei == ieiDRXParameterNBS1Mode {
		return parseNBS1DRX(value, &p.NBS1DRX)
	}

	return parsePowerSaving(iei, value, &p.T3412Extended, &p.T3324, &p.ExtendedDRX)
}

func (p PowerSavingGrant) appendNBS1DRX(o *nas.OptionalWriter) {
	appendNBS1DRX(o, p.NBS1DRX)
}

// NBS1DRXParameter is the NB-S1 mode DRX value of the NB-S1 DRX parameter IE (TS 24.301 §9.9.3.63).
type NBS1DRXParameter uint8

// ParseNBS1DRXParameter decodes an NB-S1 DRX parameter IE value.
func ParseNBS1DRXParameter(b []byte) (NBS1DRXParameter, error) {
	if len(b) < 1 {
		return 0, fmt.Errorf("eps: NB-S1 DRX parameter: want 1 octet, got %d", len(b))
	}

	return NBS1DRXParameter(b[0] & 0x0F), nil
}

// MarshalBinary encodes the NB-S1 DRX parameter IE value.
func (p NBS1DRXParameter) MarshalBinary() ([]byte, error) {
	return []byte{uint8(p) & 0x0F}, nil
}

// CycleT returns the DRX cycle parameter T, or 0 when the value asks for the cell specific DRX value (TS 24.301 table 9.9.3.63.1).
func (p NBS1DRXParameter) CycleT() uint16 {
	if p < 1 || p > 6 {
		return 0
	}

	return 16 << p
}

func parseNBS1DRX(value []byte, dst **NBS1DRXParameter) (bool, error) {
	parsed, err := ParseNBS1DRXParameter(value)
	if err != nil {
		return false, err
	}

	*dst = &parsed

	return true, nil
}

func appendNBS1DRX(o *nas.OptionalWriter, p *NBS1DRXParameter) {
	if p != nil {
		o.TLV(ieiDRXParameterNBS1Mode, []byte{uint8(*p) & 0x0F})
	}
}

func appendPowerSaving(o *nas.OptionalWriter, t3412Ext *nas.GPRSTimer3, t3324 *nas.GPRSTimer2, edrx *nas.ExtendedDRXParameters, t3324First bool) error {
	writeT3324 := func() error {
		if t3324 == nil {
			return nil
		}

		raw, err := t3324.MarshalBinary()
		if err != nil {
			return err
		}

		o.TLV(ieiT3324Value, raw)

		return nil
	}

	if t3324First {
		if err := writeT3324(); err != nil {
			return err
		}
	}

	if t3412Ext != nil {
		raw, err := t3412Ext.MarshalBinary()
		if err != nil {
			return err
		}

		o.TLV(ieiT3412ExtendedValue, raw)
	}

	if !t3324First {
		if err := writeT3324(); err != nil {
			return err
		}
	}

	if edrx != nil {
		raw, err := edrx.MarshalBinary()
		if err != nil {
			return err
		}

		o.TLV(ieiExtendedDRXParameters, raw)
	}

	return nil
}

func parsePowerSaving(iei uint8, value []byte, t3412Ext **nas.GPRSTimer3, t3324 **nas.GPRSTimer2, edrx **nas.ExtendedDRXParameters) (bool, error) {
	switch iei {
	case ieiT3412ExtendedValue:
		parsed, err := nas.ParseGPRSTimer3(value)
		if err != nil {
			return false, err
		}

		*t3412Ext = &parsed
	case ieiT3324Value:
		parsed, err := nas.ParseGPRSTimer2(value)
		if err != nil {
			return false, err
		}

		*t3324 = &parsed
	case ieiExtendedDRXParameters:
		parsed, err := nas.ParseExtendedDRXParameters(value)
		if err != nil {
			return false, err
		}

		*edrx = &parsed
	default:
		return false, nil
	}

	return true, nil
}
