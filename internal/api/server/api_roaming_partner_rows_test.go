// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/dbwriter"
)

const (
	rowRoamerIMSI = "208930000000001"
	rowLocalIMSI  = Imsi
)

type roamingPartnerRow struct {
	SubscriberID   string `json:"subscriber_id"`
	RoamingPartner string `json:"roaming_partner"`
}

type roamingPartnerRowsEnvelope struct {
	Result struct {
		Items []roamingPartnerRow `json:"items"`
	} `json:"result"`
	Error string `json:"error,omitempty"`
}

func partnersBySubscriber(t *testing.T, client *http.Client, url, token string) map[string]string {
	t.Helper()

	code, resp, err := apiDo[roamingPartnerRowsEnvelope](client, "GET", url, token, nil)
	if err != nil || code != http.StatusOK {
		t.Fatalf("GET %s: code=%d err=%v (%+v)", url, code, err, resp)
	}

	out := make(map[string]string, len(resp.Result.Items))
	for _, item := range resp.Result.Items {
		out[item.SubscriberID] = item.RoamingPartner
	}

	return out
}

func assertRoamingPartners(t *testing.T, got map[string]string, partner string) {
	t.Helper()

	if got[rowRoamerIMSI] != partner {
		t.Fatalf("roamer row roaming_partner = %q, want %q", got[rowRoamerIMSI], partner)
	}

	if v, ok := got[rowLocalIMSI]; !ok || v != "" {
		t.Fatalf("local row roaming_partner = %q (present %v), want an empty field on a listed row", v, ok)
	}
}

func TestFlowReportsNameTheRoamingPartner(t *testing.T) {
	env, client, token, partner := roamingPartnerWithRoamers(t, []heldRoamer{
		{imsi: rowRoamerIMSI, regType: db.UERegistrationTypeAMF3GPPAccess, node: "node-1"},
	})

	createOwnSubscriber(t, env, client, token)

	now := time.Now().Add(-time.Second).UnixMilli()

	for _, imsi := range []string{rowRoamerIMSI, rowLocalIMSI} {
		fr := &dbwriter.FlowReport{SubscriberID: imsi, SourceIP: "10.45.0.1", DestinationIP: "8.8.8.8", Protocol: 17, StartTime: now, EndTime: now}
		if err := env.DB.InsertFlowReports(context.Background(), []*dbwriter.FlowReport{fr}); err != nil {
			t.Fatalf("InsertFlowReports: %s", err)
		}
	}

	assertRoamingPartners(t, partnersBySubscriber(t, client, env.Server.URL+"/api/v1/flow-reports", token), partner.Name)
}

func TestRadioEventsNameTheRoamingPartner(t *testing.T) {
	env, client, token, partner := roamingPartnerWithRoamers(t, []heldRoamer{
		{imsi: rowRoamerIMSI, regType: db.UERegistrationTypeAMF3GPPAccess, node: "node-1"},
	})

	for i, imsi := range []string{rowRoamerIMSI, rowLocalIMSI} {
		if err := env.DB.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
			Timestamp:   time.Now().UnixMilli() + int64(i),
			Protocol:    "NGAP",
			MessageType: "InitialUEMessage",
			Direction:   "inbound",
			IMSI:        imsi,
			Raw:         []byte{0},
		}); err != nil {
			t.Fatalf("InsertRadioEvent: %s", err)
		}
	}

	assertRoamingPartners(t, partnersBySubscriber(t, client, env.Server.URL+"/api/v1/ran/events", token), partner.Name)
}
