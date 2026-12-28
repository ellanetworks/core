// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package pws_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/pws"
)

func TestEncodeTextGSM7(t *testing.T) {
	c, err := pws.EncodeText("hello")
	if err != nil {
		t.Fatal(err)
	}

	if c.DataCodingScheme != pws.DataCodingGSM7 {
		t.Fatalf("data coding scheme = %#x", c.DataCodingScheme)
	}

	if len(c.CBData) != 1+82+1 {
		t.Fatalf("CB data length = %d", len(c.CBData))
	}

	if c.CBData[0] != 1 {
		t.Fatalf("pages = %d", c.CBData[0])
	}

	if !bytes.Equal(c.CBData[1:5], []byte{0xe8, 0x32, 0x9b, 0xfd}) {
		t.Fatalf("packed = % x", c.CBData[1:5])
	}

	if c.CBData[5] != 0x06|0x0d<<3 {
		t.Fatalf("fifth octet = %#x", c.CBData[5])
	}

	if c.CBData[83] != 5 {
		t.Fatalf("page length = %d", c.CBData[83])
	}
}

func TestEncodeTextGSM7PaddingIsCarriageReturn(t *testing.T) {
	c, err := pws.EncodeText("")
	if err != nil {
		t.Fatal(err)
	}

	page := c.CBData[1:83]
	if page[0] != 0x0d|0x0d<<7&0xff {
		t.Fatalf("first padding octet = %#x", page[0])
	}

	if page[81]&0xf8 != 0 {
		t.Fatalf("last octet spare bits = %#x", page[81])
	}

	if c.CBData[83] != 0 {
		t.Fatalf("page length = %d", c.CBData[83])
	}
}

func TestEncodeTextGSM7Pages(t *testing.T) {
	c, err := pws.EncodeText(strings.Repeat("a", 94))
	if err != nil {
		t.Fatal(err)
	}

	if c.CBData[0] != 2 {
		t.Fatalf("pages = %d", c.CBData[0])
	}

	if c.CBData[83] != 82 || c.CBData[166] != 1 {
		t.Fatalf("page lengths = %d, %d", c.CBData[83], c.CBData[166])
	}
}

func TestEncodeTextGSM7EscapeNotSplit(t *testing.T) {
	c, err := pws.EncodeText(strings.Repeat("a", 92) + "€")
	if err != nil {
		t.Fatal(err)
	}

	if c.CBData[0] != 2 {
		t.Fatalf("pages = %d", c.CBData[0])
	}

	if c.CBData[83] != byte((92*7+7)/8) {
		t.Fatalf("first page length = %d", c.CBData[83])
	}
}

func TestEncodeTextLimits(t *testing.T) {
	if _, err := pws.EncodeText(strings.Repeat("a", pws.MaxGSM7Characters)); err != nil {
		t.Fatalf("maximum GSM 7-bit text: %v", err)
	}

	if _, err := pws.EncodeText(strings.Repeat("a", pws.MaxGSM7Characters+1)); !errors.Is(err, pws.ErrTextTooLong) {
		t.Fatalf("err = %v", err)
	}

	if _, err := pws.EncodeText(strings.Repeat("日", pws.MaxUCS2Characters+1)); !errors.Is(err, pws.ErrTextTooLong) {
		t.Fatalf("err = %v", err)
	}
}

func TestEncodeTextUCS2(t *testing.T) {
	c, err := pws.EncodeText("日本")
	if err != nil {
		t.Fatal(err)
	}

	if c.DataCodingScheme != pws.DataCodingUCS2 {
		t.Fatalf("data coding scheme = %#x", c.DataCodingScheme)
	}

	if !bytes.Equal(c.CBData[1:7], []byte{0x65, 0xe5, 0x67, 0x2c, 0x00, 0x0d}) {
		t.Fatalf("page = % x", c.CBData[1:7])
	}

	if c.CBData[83] != 4 {
		t.Fatalf("page length = %d", c.CBData[83])
	}
}

func TestNextSerialNumber(t *testing.T) {
	first := pws.NextSerialNumber(4370, nil, false, false)
	if first != 0x4000 {
		t.Fatalf("first = %#x", first)
	}

	second := pws.NextSerialNumber(4370, &first, false, false)
	if pws.MessageCode(second) != 1 {
		t.Fatalf("second code = %d", pws.MessageCode(second))
	}

	last := uint16(0x4000 | 0x3ff<<4)
	if wrapped := pws.NextSerialNumber(4370, &last, false, false); pws.MessageCode(wrapped) != 0 {
		t.Fatalf("wrapped code = %d", pws.MessageCode(wrapped))
	}

	etws := pws.NextSerialNumber(4352, nil, true, true)
	if etws != 0x4000|0x300<<4 {
		t.Fatalf("ETWS = %#x", etws)
	}

	next := pws.NextSerialNumber(4352, &etws, false, true)
	if next != 0x4000|0x101<<4 {
		t.Fatalf("next ETWS = %#x", next)
	}
}

func TestWarningType(t *testing.T) {
	w := pws.Warning{MessageIdentifier: 4353, EmergencyUserAlert: true, Popup: true}

	got, ok := w.WarningType()
	if !ok || got != [2]byte{0x03, 0x80} {
		t.Fatalf("warning type = % x, %v", got, ok)
	}

	cmas := pws.Warning{MessageIdentifier: 4370}
	if _, ok := cmas.WarningType(); ok {
		t.Fatal("CMAS warning has a warning type")
	}
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name string
		w    pws.Warning
		ok   bool
	}{
		{"cmas", pws.Warning{MessageIdentifier: 4370, Text: "x", RepetitionPeriod: 60}, true},
		{"etws primary only", pws.Warning{MessageIdentifier: 4352, EmergencyUserAlert: true, RepetitionPeriod: 0, NumberOfBroadcasts: 1}, true},
		{"unknown identifier", pws.Warning{MessageIdentifier: 4383, Text: "x", RepetitionPeriod: 60}, false},
		{"cmas without text", pws.Warning{MessageIdentifier: 4371, RepetitionPeriod: 60}, false},
		{"cmas with popup", pws.Warning{MessageIdentifier: 4371, Text: "x", Popup: true, RepetitionPeriod: 60}, false},
		{"repetition too long", pws.Warning{MessageIdentifier: 4371, Text: "x", RepetitionPeriod: 131072}, false},
		{"zero repetition, many broadcasts", pws.Warning{MessageIdentifier: 4371, Text: "x", NumberOfBroadcasts: 2}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.w.Validate(); (err == nil) != tc.ok {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestState(t *testing.T) {
	created := time.Unix(1000, 0)
	w := pws.Warning{CreatedAt: created, RepetitionPeriod: 10, NumberOfBroadcasts: 3}

	if s := w.State(created.Add(29 * time.Second)); s != pws.StateActive {
		t.Fatalf("state = %s", s)
	}

	if s := w.State(created.Add(30 * time.Second)); s != pws.StateFinished {
		t.Fatalf("state = %s", s)
	}

	w.NumberOfBroadcasts = 0
	if s := w.State(created.Add(time.Hour)); s != pws.StateActive {
		t.Fatalf("indefinite state = %s", s)
	}

	w.CancelledAt = &created
	if s := w.State(created); s != pws.StateCancelled {
		t.Fatalf("state = %s", s)
	}
}

func TestTargets(t *testing.T) {
	plmn := &models.PlmnID{Mcc: "001", Mnc: "01"}
	served := []models.Tai{{PlmnID: plmn, Tac: "000001"}}

	all := pws.Warning{}
	if !all.Targets(served) {
		t.Fatal("warning without tracking areas does not target every radio")
	}

	other := pws.Warning{TrackingAreas: []models.Tai{{PlmnID: plmn, Tac: "000002"}}}
	if other.Targets(served) {
		t.Fatal("warning targets a radio outside its tracking areas")
	}

	same := pws.Warning{TrackingAreas: []models.Tai{{PlmnID: plmn, Tac: "000001"}}}
	if !same.Targets(served) {
		t.Fatal("warning misses a radio in its tracking areas")
	}
}

func TestEncodeTextRejectsCharactersOutsideUCS2(t *testing.T) {
	if _, err := pws.EncodeText("fire \U0001F525"); !errors.Is(err, pws.ErrUnsupportedCharacter) {
		t.Fatalf("err = %v", err)
	}
}

func TestReloadSendsRemainingBroadcasts(t *testing.T) {
	created := time.Unix(1000, 0)
	w := pws.Warning{CreatedAt: created, RepetitionPeriod: 60, NumberOfBroadcasts: 10}

	cases := map[time.Duration]uint16{
		0:                              10,
		30 * time.Second:               10,
		9 * time.Minute:                1,
		8*time.Minute + 30*time.Second: 2,
	}

	for elapsed, want := range cases {
		if got := w.Reload(created.Add(elapsed)).NumberOfBroadcasts; got != want {
			t.Errorf("after %s: %d broadcasts, want %d", elapsed, got, want)
		}
	}

	indefinite := pws.Warning{CreatedAt: created, RepetitionPeriod: 60}
	if got := indefinite.Reload(created.Add(time.Hour)).NumberOfBroadcasts; got != 0 {
		t.Fatalf("indefinite warning reloaded with %d broadcasts", got)
	}
}
