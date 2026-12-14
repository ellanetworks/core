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
}

func (p PowerSavingRequest) appendTimers(o *nas.OptionalWriter) error {
	return appendPowerSaving(o, p.T3412Extended, p.T3324, p.ExtendedDRX, true)
}

func (p *PowerSavingRequest) parseTimer(iei uint8, value []byte) (bool, error) {
	return parsePowerSaving(iei, value, &p.T3412Extended, &p.T3324, &p.ExtendedDRX)
}

// PowerSavingGrant is the network's PSM and eDRX grant in an ATTACH ACCEPT or TRACKING AREA UPDATE ACCEPT (TS 24.301 §5.5.1.2.4, §5.5.3.2.4).
type PowerSavingGrant struct {
	T3412Extended *nas.GPRSTimer3
	T3324         *nas.GPRSTimer2
	ExtendedDRX   *nas.ExtendedDRXParameters
}

func (p PowerSavingGrant) appendTimers(o *nas.OptionalWriter) error {
	return appendPowerSaving(o, p.T3412Extended, p.T3324, p.ExtendedDRX, false)
}

func (p *PowerSavingGrant) parseTimer(iei uint8, value []byte) (bool, error) {
	return parsePowerSaving(iei, value, &p.T3412Extended, &p.T3324, &p.ExtendedDRX)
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
