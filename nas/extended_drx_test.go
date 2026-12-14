// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package nas

import (
	"bytes"
	"testing"
	"time"
)

func TestExtendedDRXParametersRoundTrip(t *testing.T) {
	for _, raw := range [][]byte{{0x35}, {0xF0}, {0x0D, 0x01}} {
		e, err := ParseExtendedDRXParameters(raw)
		if err != nil {
			t.Fatal(err)
		}

		out, err := e.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}

		if !bytes.Equal(out, raw) {
			t.Fatalf("round trip of % x gave % x", raw, out)
		}
	}

	if _, err := ParseExtendedDRXParameters(nil); err == nil {
		t.Fatal("empty value parsed")
	}

	if _, err := (ExtendedDRXParameters{Value: 16}).MarshalBinary(); err == nil {
		t.Fatal("5-bit eDRX value encoded")
	}
}

func TestExtendedDRXParametersWBS1(t *testing.T) {
	cases := []struct {
		value, ptw uint8
		cycle, win time.Duration
	}{
		{0, 0, 5120 * time.Millisecond, 1280 * time.Millisecond},
		{1, 1, 10240 * time.Millisecond, 2560 * time.Millisecond},
		{5, 3, 81920 * time.Millisecond, 5120 * time.Millisecond},
		{13, 15, 2621440 * time.Millisecond, 20480 * time.Millisecond},
		{15, 7, 2621440 * time.Millisecond, 10240 * time.Millisecond},
	}

	for _, c := range cases {
		e := ExtendedDRXParameters{Value: c.value, PagingTimeWindow: c.ptw}
		if got := e.WBS1Cycle(); got != c.cycle {
			t.Errorf("value %d: cycle %v, want %v", c.value, got, c.cycle)
		}

		if got := e.WBS1PagingTimeWindow(); got != c.win {
			t.Errorf("window %d: %v, want %v", c.ptw, got, c.win)
		}
	}
}
