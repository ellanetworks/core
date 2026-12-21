// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package udm

import (
	"bytes"
	"testing"
)

// TS 33.401 §A.2
func TestDeriveKASMEMatchesOpen5GS(t *testing.T) {
	ck := make([]byte, 16)
	ik := make([]byte, 16)

	for i := range ck {
		ck[i] = byte(i)
		ik[i] = byte(0x10 + i)
	}

	sqn := []byte{0, 0, 0, 0, 0, 0x21}
	ak := []byte{0xa0, 0xa1, 0xa2, 0xa3, 0xa4, 0xa5}

	sqnXorAK := make([]byte, 6)
	for i := range sqnXorAK {
		sqnXorAK[i] = sqn[i] ^ ak[i]
	}

	cases := []struct {
		snID  string
		kasme string
	}{
		{"00f110", "f0080dc979b6f8451266760d8531bf2eb116c91a9f82725021026c4d22ee9224"},
		{"99f999", "f437fb63795c0a8c1588ddc85306a503bb23fa0130fb181bfaf7f979c8a97724"},
		{"130510", "97611b0345886aa881cd18f6fc67a79767206689c055d00cc5615240695b7c66"},
		{"030268", "364ddfdefcc23e011826a60025357f78468aa7b8a03b115fe3447bb93d20ee9a"},
		{"130062", "c9878f27e66bcf4b0747f4cf595928fd269ae93a8ae903eada432afc919f6df1"},
		{"130014", "ddacf28768fb11bfacbfa1a9279dfc82df13c4ac80c59419d2ab59a37aed1c71"},
	}

	for _, c := range cases {
		t.Run(c.snID, func(t *testing.T) {
			got, err := deriveKASME(ck, ik, mustHex(t, c.snID), sqnXorAK)
			if err != nil {
				t.Fatal(err)
			}

			if want := mustHex(t, c.kasme); !bytes.Equal(got, want) {
				t.Fatalf("K_ASME = %x, want %x", got, want)
			}
		})
	}
}
