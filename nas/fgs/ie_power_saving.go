// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package fgs

import "github.com/ellanetworks/core/nas"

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
