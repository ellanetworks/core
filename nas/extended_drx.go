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

// NBS1 returns the parameters as a UE in NB-S1 or NB-N1 mode interprets them, and false when it interprets them as absent (TS 24.008 table 10.5.5.32, NOTE 4 and NOTE 5).
func (e ExtendedDRXParameters) NBS1() (ExtendedDRXParameters, bool) {
	out := e
	out.Rest = append([]byte(nil), e.Rest...)

	switch e.Value & 0x0F {
	case 0x00, 0x01:
		return ExtendedDRXParameters{}, false
	case 0x04, 0x06, 0x07, 0x08:
		out.Value = 0x02
	}

	return out, true
}

var nbS1EDRXHyperframes = [16]uint16{2, 2, 2, 4, 2, 8, 2, 2, 2, 16, 32, 64, 128, 256, 512, 1024}

// NBS1Hyperframes returns the eDRX cycle length in NB-S1 and NB-N1 mode, in hyperframes (TS 24.008 table 10.5.5.32).
func (e ExtendedDRXParameters) NBS1Hyperframes() uint16 {
	return nbS1EDRXHyperframes[e.Value&0x0F]
}

// NBS1Cycle returns the eDRX cycle length in NB-S1 and NB-N1 mode (TS 24.008 table 10.5.5.32).
func (e ExtendedDRXParameters) NBS1Cycle() time.Duration {
	return time.Duration(e.NBS1Hyperframes()) * 10240 * time.Millisecond
}

// NBS1PagingTimeWindow returns the paging time window length in NB-S1 and NB-N1 mode (TS 24.008 table 10.5.5.32).
func (e ExtendedDRXParameters) NBS1PagingTimeWindow() time.Duration {
	return time.Duration(e.PagingTimeWindow&0x0F+1) * 2560 * time.Millisecond
}
