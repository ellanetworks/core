// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package integration_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/tester/scenarios"
)

const imsEmergencyScenario = "ims/5g_emergency_call"

func setUpEmergencyCalls(ctx context.Context, t *testing.T) {
	t.Helper()

	psap := &scenarios.PSAP{}

	deadline := time.Now().Add(time.Minute)

	for {
		err := psap.Do(ctx, http.MethodPost, "/api/v1/init", map[string]string{"email": scenarios.PSAPEmail, "password": scenarios.PSAPPassword}, nil)
		if err == nil {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("initialize Ella PSAP: %v", err)
		}

		time.Sleep(time.Second)
	}

	logged, err := scenarios.PSAPLogin(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if err := logged.Do(ctx, http.MethodPost, "/api/v1/sip-trunks", map[string]any{
		"name": scenarios.PSAPTrunk, "enabled": true, "inbound_cidrs": []string{"10.3.0.6/32"},
	}, nil); err != nil {
		t.Fatalf("add Ella IMS as a SIP trunk of Ella PSAP: %v", err)
	}

	var trunk struct {
		ID string `json:"id"`
	}

	if err := callIMS(ctx, http.MethodPost, "/api/v1/sip-trunks", map[string]any{
		"name": "psap", "addresses": []map[string]any{{"host": scenarios.PSAPSIP, "port": 5060, "transport": "tcp"}},
		"domain": "psap.example.org", "trusted": true, "emergency": true, "keepalive_interval": 0,
	}, &trunk); err != nil {
		t.Fatalf("add Ella PSAP as a SIP trunk of Ella IMS: %v", err)
	}

	if err := postIMS(ctx, "/api/v1/emergency-routes", map[string]any{"name": "Default", "trunks": []string{trunk.ID}}); err != nil {
		t.Fatalf("add the emergency route of Ella IMS: %v", err)
	}

	var emergency map[string]any
	if err := callIMS(ctx, http.MethodGet, "/api/v1/emergency", nil, &emergency); err != nil {
		t.Fatalf("get the emergency settings of Ella IMS: %v", err)
	}

	emergency["enabled"] = true
	emergency["provider"] = map[string]any{"name": "Ella Networks", "contact": "tel:+15550100", "languages": []string{"en"}}

	if err := sendIMS(ctx, http.MethodPut, "/api/v1/emergency", emergency); err != nil {
		t.Fatalf("enable emergency calls in Ella IMS: %v", err)
	}
}
