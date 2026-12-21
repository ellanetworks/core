// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"encoding/hex"
	"testing"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/udm"
)

type snIDRecorder struct {
	snID []byte
}

func (r *snIDRecorder) GenerateEPSVector(_ context.Context, _ string, plmnID []byte, _, _ string) (*udm.EPSAV, error) {
	r.snID = append([]byte(nil), plmnID...)
	return &udm.EPSAV{}, nil
}

// TS 33.401 §A.2
func TestAuthenticationVectorServingNetworkIdentity(t *testing.T) {
	cases := []struct {
		mcc, mnc string
		snID     string
	}{
		{"001", "01", "00f110"},
		{"999", "99", "99f999"},
		{"315", "010", "130510"},
		{"302", "860", "030268"},
		{"310", "260", "130062"},
		{"310", "410", "130014"},
	}

	for _, c := range cases {
		t.Run(c.mcc+"/"+c.mnc, func(t *testing.T) {
			rec := &snIDRecorder{}
			m := New(rec, fakeBearerStore{}, &fakeSessionManager{})
			ue := m.NewUe(t.Context(), &captureConn{}, 7)
			ue.SetIMSIForTest(c.mcc + c.mnc + "0000000001"[:15-len(c.mcc)-len(c.mnc)])

			if _, err := m.AuthenticationVector(t.Context(), ue, models.PlmnID{Mcc: c.mcc, Mnc: c.mnc}, nil); err != nil {
				t.Fatal(err)
			}

			if got := hex.EncodeToString(rec.snID); got != c.snID {
				t.Fatalf("SN id = %s, want %s", got, c.snID)
			}
		})
	}
}
