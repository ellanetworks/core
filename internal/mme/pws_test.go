// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"errors"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/pws"
	"github.com/ellanetworks/core/s1ap"
)

func decodeWriteReplaceWarning(t *testing.T, w *pws.Warning) *s1ap.WriteReplaceWarningRequest {
	t.Helper()

	req, err := BuildWriteReplaceWarningRequest(w)
	if err != nil {
		t.Fatal(err)
	}

	b, err := req.Marshal()
	if err != nil {
		t.Fatal(err)
	}

	pdu, err := s1ap.Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}

	im, ok := pdu.(*s1ap.InitiatingMessage)
	if !ok || im.ProcedureCode != s1ap.ProcWriteReplaceWarning {
		t.Fatalf("unexpected PDU %T", pdu)
	}

	got, err := s1ap.ParseWriteReplaceWarningRequest(im.Value)
	if err != nil {
		t.Fatal(err)
	}

	return got
}

func TestWriteReplaceWarningExtendedRepetitionPeriod(t *testing.T) {
	got := decodeWriteReplaceWarning(t, &pws.Warning{
		MessageIdentifier: 4370, SerialNumber: 0x4010, Text: "Evacuate", RepetitionPeriod: 5000, CreatedAt: time.Now(),
		TrackingAreas: []models.Tai{{PlmnID: &models.PlmnID{Mcc: "001", Mnc: "01"}, Tac: "000001"}},
	})

	if got.RepetitionPeriod != maxS1APRepetitionPeriod || got.ExtendedRepetitionPeriod == nil || *got.ExtendedRepetitionPeriod != 5000 {
		t.Fatalf("repetition period %d, extended %v", got.RepetitionPeriod, got.ExtendedRepetitionPeriod)
	}

	if got.ConcurrentWarningMessageIndicator == nil || got.WarningType != nil {
		t.Fatal("expected the concurrent warning indicator and no warning type")
	}

	if got.DataCodingScheme == nil || *got.DataCodingScheme != s1ap.DataCodingScheme(pws.DataCodingGSM7) || got.WarningMessageContents == nil {
		t.Fatal("missing content")
	}

	if got.WarningAreaList == nil || got.WarningAreaList.TrackingAreaListforWarning == nil || (*got.WarningAreaList.TrackingAreaListforWarning)[0].TAC != 1 {
		t.Fatalf("warning area list %+v", got.WarningAreaList)
	}
}

func TestWriteReplaceWarningETWSWithoutText(t *testing.T) {
	got := decodeWriteReplaceWarning(t, &pws.Warning{
		MessageIdentifier: 4352, SerialNumber: 0x7000, EmergencyUserAlert: true, Popup: true, RepetitionPeriod: 10, CreatedAt: time.Now(),
	})

	if got.RepetitionPeriod != 10 || got.ExtendedRepetitionPeriod != nil {
		t.Fatalf("repetition period %d, extended %v", got.RepetitionPeriod, got.ExtendedRepetitionPeriod)
	}

	if got.WarningType == nil || got.WarningType[0] != 0x01 || got.WarningType[1] != 0x80 {
		t.Fatalf("warning type %v", got.WarningType)
	}

	if got.WarningAreaList != nil || got.DataCodingScheme != nil || got.WarningMessageContents != nil {
		t.Fatal("expected no area list and no content")
	}
}

func TestWarningAreaListWithOnlyNRTrackingAreas(t *testing.T) {
	w := &pws.Warning{TrackingAreas: []models.Tai{{PlmnID: &models.PlmnID{Mcc: "001", Mnc: "01"}, Tac: "010000"}}}

	if _, err := warningAreaList(w); !errors.Is(err, errNoS1APTrackingArea) {
		t.Fatalf("err = %v", err)
	}
}
