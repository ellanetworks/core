// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package impl

import (
	"errors"
	"testing"
)

// TS 38.413 §9.3.3.5, TS 36.413 §9.2.3.8
func TestPLMNIdentityRoundTrip(t *testing.T) {
	tests := []struct {
		mcc, mnc string
		want     [3]byte
	}{
		{"001", "01", [3]byte{0x00, 0xf1, 0x10}},
		{"208", "93", [3]byte{0x02, 0xf8, 0x39}},
		{"302", "860", [3]byte{0x03, 0x82, 0x06}},
		{"310", "260", [3]byte{0x13, 0x20, 0x06}},
		{"310", "410", [3]byte{0x13, 0x40, 0x01}},
		{"315", "010", [3]byte{0x13, 0x05, 0x01}},
		{"999", "999", [3]byte{0x99, 0x99, 0x99}},
	}

	for _, tt := range tests {
		t.Run(tt.mcc+"-"+tt.mnc, func(t *testing.T) {
			got, err := EncodePLMNIdentity(tt.mcc, tt.mnc)
			if err != nil {
				t.Fatal(err)
			}

			if got != tt.want {
				t.Fatalf("encoded % x, want % x", got, tt.want)
			}

			mcc, mnc, err := DecodePLMNIdentity(tt.want)
			if err != nil {
				t.Fatal(err)
			}

			if mcc != tt.mcc || mnc != tt.mnc {
				t.Errorf("decoded %s-%s, want %s-%s", mcc, mnc, tt.mcc, tt.mnc)
			}
		})
	}
}

func TestEncodePLMNIdentityRejectsMalformed(t *testing.T) {
	for _, tc := range []struct{ mcc, mnc string }{
		{"20", "93"},
		{"208", "9"},
		{"208", "9333"},
		{"2a8", "93"},
		{"208", "?3"},
		{"208", "?93"},
		{"", ""},
	} {
		if b, err := EncodePLMNIdentity(tc.mcc, tc.mnc); !errors.Is(err, ErrPLMNIdentity) {
			t.Errorf("EncodePLMNIdentity(%q, %q) = % x, %v; want %v", tc.mcc, tc.mnc, b, err, ErrPLMNIdentity)
		}
	}
}

func TestDecodePLMNIdentityRejectsNonDecimal(t *testing.T) {
	for _, b := range [][3]byte{
		{0x0a, 0xf1, 0x10},
		{0x00, 0x0f, 0x10},
		{0x00, 0xf1, 0x1f},
		{0x00, 0xf1, 0xf0},
		{0xff, 0xff, 0xff},
	} {
		if mcc, mnc, err := DecodePLMNIdentity(b); !errors.Is(err, ErrPLMNIdentity) {
			t.Errorf("DecodePLMNIdentity(% x) = %q, %q, %v; want %v", b, mcc, mnc, err, ErrPLMNIdentity)
		}
	}
}
