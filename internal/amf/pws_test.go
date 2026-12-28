// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf_test

import (
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/amf"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/pws"
	"github.com/ellanetworks/core/ngap"
)

func TestBuildWriteReplaceWarningRequest(t *testing.T) {
	req, err := amf.BuildWriteReplaceWarningRequest(&pws.Warning{
		MessageIdentifier: 4370, SerialNumber: 0x4010, Text: "日本", RepetitionPeriod: 131071, CreatedAt: time.Now(),
		TrackingAreas: []models.Tai{{PlmnID: &models.PlmnID{Mcc: "001", Mnc: "01"}, Tac: "abcdef"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	b, err := req.Marshal()
	if err != nil {
		t.Fatal(err)
	}

	pdu, err := ngap.Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}

	im, ok := pdu.(*ngap.InitiatingMessage)
	if !ok || im.ProcedureCode != ngap.ProcWriteReplaceWarning {
		t.Fatalf("unexpected PDU %T", pdu)
	}

	got, err := ngap.ParseWriteReplaceWarningRequest(im.Value)
	if err != nil {
		t.Fatal(err)
	}

	if got.RepetitionPeriod != 131071 || got.NumberOfBroadcastsRequested != 0 || got.ConcurrentWarningMessageInd == nil {
		t.Fatalf("unexpected request %+v", got)
	}

	if got.DataCodingScheme == nil || *got.DataCodingScheme != ngap.DataCodingScheme(pws.DataCodingUCS2) || len(got.WarningMessageContents) == 0 {
		t.Fatal("missing UCS-2 content")
	}

	if got.WarningAreaList == nil || got.WarningAreaList.TAIListForWarning == nil || (*got.WarningAreaList.TAIListForWarning)[0].TAC != 0xabcdef {
		t.Fatalf("warning area list %+v", got.WarningAreaList)
	}
}
