// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package client_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/ellanetworks/core/client"
)

func TestListNetworkInterfaces_Success(t *testing.T) {
	fake := &fakeRequester{
		response: &client.RequestResponse{
			StatusCode: 200,
			Headers:    http.Header{},
			Result: []byte(`{
				"n2": {"addresses": ["10.0.0.2"], "ngap_port": 38412, "s1ap_port": 36412, "interface": "eth0"},
				"n3": {"name": "eth1", "addresses": ["10.0.0.3"], "external_address": "1.2.3.4"},
				"n6": {"name": "eth2", "addresses": ["10.0.0.6"]},
				"api": {"addresses": ["10.0.0.1"], "port": 5002},
				"n32": {"addresses": ["10.0.0.32"], "port": 443, "interface": "ens5"}
			}`),
		},
		err: nil,
	}
	clientObj := &client.Client{
		Requester: fake,
	}

	ctx := context.Background()

	ifs, err := clientObj.ListNetworkInterfaces(ctx)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	if ifs.N3.ExternalAddress != "1.2.3.4" {
		t.Errorf("expected N3 external address 1.2.3.4, got: %s", ifs.N3.ExternalAddress)
	}

	if ifs.N2.NGAPPort != 38412 || ifs.N2.S1APPort != 36412 {
		t.Errorf("expected N2 ports 38412 and 36412, got: %d and %d", ifs.N2.NGAPPort, ifs.N2.S1APPort)
	}

	if ifs.API.Port != 5002 {
		t.Errorf("expected API port 5002, got: %d", ifs.API.Port)
	}

	if ifs.Diameter != nil {
		t.Errorf("expected no Diameter interface, got: %+v", ifs.Diameter)
	}

	if ifs.N32 == nil || len(ifs.N32.Addresses) != 1 || ifs.N32.Addresses[0] != "10.0.0.32" || ifs.N32.Port != 443 || ifs.N32.Interface != "ens5" {
		t.Errorf("unexpected N32 interface: %+v", ifs.N32)
	}
}

func TestUpdateN3Interface_Success(t *testing.T) {
	fake := &fakeRequester{
		response: &client.RequestResponse{
			StatusCode: 200,
			Headers:    http.Header{},
			Result:     []byte(`{"message": "N3 interface updated"}`),
		},
		err: nil,
	}
	clientObj := &client.Client{
		Requester: fake,
	}

	opts := &client.UpdateN3InterfaceOptions{
		ExternalAddress: "1.2.3.4",
	}

	ctx := context.Background()

	err := clientObj.UpdateN3Interface(ctx, opts)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
}
