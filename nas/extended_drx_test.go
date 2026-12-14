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

func TestExtendedDRXParametersNBS1(t *testing.T) {
	cases := []struct {
		value     uint8
		ok        bool
		read      uint8
		cycle     time.Duration
		hyperfrms uint16
	}{
		{0x00, false, 0, 0, 0},
		{0x01, false, 0, 0, 0},
		{0x02, true, 0x02, 20480 * time.Millisecond, 2},
		{0x03, true, 0x03, 40960 * time.Millisecond, 4},
		{0x04, true, 0x02, 20480 * time.Millisecond, 2},
		{0x05, true, 0x05, 81920 * time.Millisecond, 8},
		{0x06, true, 0x02, 20480 * time.Millisecond, 2},
		{0x07, true, 0x02, 20480 * time.Millisecond, 2},
		{0x08, true, 0x02, 20480 * time.Millisecond, 2},
		{0x09, true, 0x09, 163840 * time.Millisecond, 16},
		{0x0D, true, 0x0D, 2621440 * time.Millisecond, 256},
		{0x0E, true, 0x0E, 5242880 * time.Millisecond, 512},
		{0x0F, true, 0x0F, 10485760 * time.Millisecond, 1024},
	}

	for _, c := range cases {
		e, ok := ExtendedDRXParameters{PagingTimeWindow: 3, Value: c.value}.NBS1()
		if ok != c.ok {
			t.Fatalf("value %#x: ok %t, want %t", c.value, ok, c.ok)
		}

		if !ok {
			continue
		}

		if e.Value != c.read || e.NBS1Cycle() != c.cycle || e.NBS1Hyperframes() != c.hyperfrms {
			t.Errorf("value %#x read as %#x, cycle %v (%d hyperframes), want %#x, %v (%d)", c.value, e.Value, e.NBS1Cycle(), e.NBS1Hyperframes(), c.read, c.cycle, c.hyperfrms)
		}

		if e.NBS1PagingTimeWindow() != 10240*time.Millisecond {
			t.Errorf("value %#x: paging time window %v, want 10.24s", c.value, e.NBS1PagingTimeWindow())
		}
	}
}
