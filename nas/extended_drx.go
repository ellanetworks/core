// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"fmt"
	"time"
)

// ExtendedDRXParameters is the Extended DRX parameters IE value (TS 24.008 §10.5.5.32).
type ExtendedDRXParameters struct {
	PagingTimeWindow uint8
	Value            uint8
	Rest             []byte
}

// ParseExtendedDRXParameters decodes an Extended DRX parameters IE value.
func ParseExtendedDRXParameters(b []byte) (ExtendedDRXParameters, error) {
	if len(b) < 1 {
		return ExtendedDRXParameters{}, fmt.Errorf("nas: extended DRX parameters: want at least 1 octet, got %d", len(b))
	}

	return ExtendedDRXParameters{
		PagingTimeWindow: b[0] >> 4,
		Value:            b[0] & 0x0F,
		Rest:             append([]byte(nil), b[1:]...),
	}, nil
}

// AppendBinary encodes the Extended DRX parameters IE value onto b.
func (e ExtendedDRXParameters) AppendBinary(b []byte) ([]byte, error) {
	if e.PagingTimeWindow > 0x0F || e.Value > 0x0F {
		return nil, fmt.Errorf("nas: extended DRX parameters: paging time window %d or eDRX value %d exceeds 4 bits", e.PagingTimeWindow, e.Value)
	}

	return append(append(b, e.PagingTimeWindow<<4|e.Value), e.Rest...), nil
}

// MarshalBinary encodes the Extended DRX parameters IE value.
func (e ExtendedDRXParameters) MarshalBinary() ([]byte, error) { return e.AppendBinary(nil) }

var wbS1EDRXCycles = [16]time.Duration{
	5120 * time.Millisecond,
	10240 * time.Millisecond,
	20480 * time.Millisecond,
	40960 * time.Millisecond,
	61440 * time.Millisecond,
	81920 * time.Millisecond,
	102400 * time.Millisecond,
	122880 * time.Millisecond,
	143360 * time.Millisecond,
	163840 * time.Millisecond,
	327680 * time.Millisecond,
	655360 * time.Millisecond,
	1310720 * time.Millisecond,
	2621440 * time.Millisecond,
	2621440 * time.Millisecond,
	2621440 * time.Millisecond,
}

// WBS1Cycle returns the eDRX cycle length in WB-S1 mode (TS 24.008 table 10.5.5.32).
func (e ExtendedDRXParameters) WBS1Cycle() time.Duration {
	return wbS1EDRXCycles[e.Value&0x0F]
}

// WBS1PagingTimeWindow returns the paging time window length in WB-S1 mode (TS 24.008 table 10.5.5.32).
func (e ExtendedDRXParameters) WBS1PagingTimeWindow() time.Duration {
	return time.Duration(e.PagingTimeWindow&0x0F+1) * 1280 * time.Millisecond
}

// String renders the parameters for logs.
func (e ExtendedDRXParameters) String() string {
	return fmt.Sprintf("eDRX value %d, paging time window %d", e.Value, e.PagingTimeWindow)
}
