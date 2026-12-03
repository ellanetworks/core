// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server_test

import (
	"net/http"
	"testing"
)

func TestEmergencyDataNetwork(t *testing.T) {
	env, client, token := newAuthedTestEnv(t)
	url := env.Server.URL
	yes := true
	simRequired, anyPhone, off, bogus := "sim_required", "any_phone", "off", "always"

	create := func(name, pool string, emergency *string, ims *bool) (int, string) {
		t.Helper()

		status, resp, err := createDataNetwork(url, client, token, &CreateDataNetworkParams{Name: name, IPv4Pool: pool, DNS: "8.8.8.8", MTU: 1400, Emergency: emergency, IMS: ims})
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}

		return status, resp.Error
	}

	if status, msg := create("sos", "10.70.0.0/24", &simRequired, nil); status != http.StatusCreated {
		t.Fatalf("create sos: status %d, %s", status, msg)
	}

	if _, resp, err := getDataNetwork(url, client, token, "sos"); err != nil || resp.Result.Emergency != simRequired || resp.Result.IMS {
		t.Fatalf("sos = %+v, err %v; want sim_required and not ims", resp.Result, err)
	}

	if _, resp, err := getDataNetwork(url, client, token, "internet"); err != nil || resp.Result.Emergency != off {
		t.Fatalf("internet = %+v, err %v; want emergency off", resp.Result, err)
	}

	for _, tc := range []struct {
		name      string
		emergency *string
		ims       *bool
		want      int
	}{
		{"sos2", &anyPhone, nil, http.StatusConflict},
		{"sos3", &bogus, nil, http.StatusBadRequest},
		{"sos4", &simRequired, &yes, http.StatusBadRequest},
	} {
		if status, msg := create(tc.name, "10.71.0.0/24", tc.emergency, tc.ims); status != tc.want {
			t.Errorf("create %s: status %d (%s), want %d", tc.name, status, msg, tc.want)
		}
	}

	status, resp, err := createPolicy(url, client, token, &CreatePolicyParams{
		Name: "on-sos", ProfileName: DefaultProfileName, SliceName: DefaultSliceName, DataNetworkName: "sos",
		SessionAmbrUplink: "1 Mbps", SessionAmbrDownlink: "1 Mbps", Var5qi: 5, Arp: 2,
	})
	if err != nil || status != http.StatusConflict {
		t.Fatalf("policy on the emergency data network: status %d, response %+v, err %v; want 409", status, resp, err)
	}

	if status, editResp, err := editDataNetwork(url, client, "sos", token, &UpdateDataNetworkParams{IPv4Pool: "10.70.0.0/24", DNS: "8.8.8.8", MTU: 1400, Emergency: &off}); err != nil || status != http.StatusOK {
		t.Fatalf("turn emergency off on sos: status %d, response %+v, err %v", status, editResp, err)
	}

	status, editResp, err := editDataNetwork(url, client, "internet", token, &UpdateDataNetworkParams{IPv4Pool: "10.45.0.0/22", DNS: "8.8.8.8", MTU: 1400, Emergency: &anyPhone})
	if err != nil || status != http.StatusConflict {
		t.Fatalf("emergency on a data network with policies: status %d, response %+v, err %v; want 409", status, editResp, err)
	}
}
