// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package fgs

import (
	"fmt"

	"github.com/ellanetworks/core/nas"
)

// UsageSetting is the UE's usage setting (TS 24.501 §9.11.3.55).
type UsageSetting uint8

// UE's usage settings (TS 24.501 §9.11.3.55).
const (
	UsageSettingVoiceCentric UsageSetting = 0
	UsageSettingDataCentric  UsageSetting = 1
)

type binaryIE interface {
	MarshalBinary() ([]byte, error)
}

func appendOptional[T any, P interface {
	*T
	binaryIE
}](o *nas.OptionalWriter, iei uint8, v P) error {
	if v == nil {
		return nil
	}

	raw, err := v.MarshalBinary()
	if err != nil {
		return err
	}

	o.TLV(iei, raw)

	return nil
}

func parseInto[T any](value []byte, parse func([]byte) (T, error), dst **T) (bool, error) {
	parsed, err := parse(value)
	if err != nil {
		return false, err
	}

	*dst = &parsed

	return true, nil
}

// NBN1DRXParameter is the NB-N1 mode DRX value of the NB-N1 mode DRX parameters IE (TS 24.501 §9.11.3.73).
type NBN1DRXParameter uint8

// ParseNBN1DRXParameter decodes an NB-N1 mode DRX parameters IE value.
func ParseNBN1DRXParameter(b []byte) (NBN1DRXParameter, error) {
	if len(b) < 1 {
		return 0, fmt.Errorf("nas/fgs: NB-N1 mode DRX parameters: want 1 octet, got %d", len(b))
	}

	return NBN1DRXParameter(b[0] & 0x0F), nil
}

// MarshalBinary encodes the NB-N1 mode DRX parameters IE value.
func (p NBN1DRXParameter) MarshalBinary() ([]byte, error) {
	return []byte{uint8(p) & 0x0F}, nil
}

// CycleT returns the DRX cycle parameter T, or 0 when the value means "DRX value not specified" (TS 24.501 table 9.11.3.73.1).
func (p NBN1DRXParameter) CycleT() uint16 {
	switch p {
	case 1, 2, 3, 4, 5:
		return 16 << p
	case 7:
		return 1024
	default:
		return 0
	}
}
