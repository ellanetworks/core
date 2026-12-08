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

const (
	imsEmergencySuffix        = "_emergency_call"
	emergencyTextESME         = "tcc"
	emergencyTextESMEPassword = "tccpass"
)

func setUpEmergencyCalls(ctx context.Context, t *testing.T) {
	t.Helper()

	logged := initPSAP(ctx, t)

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

func initPSAP(ctx context.Context, t *testing.T) *scenarios.PSAP {
	t.Helper()

	psap := &scenarios.PSAP{API: scenarios.PSAPAPI}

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

	logged, err := scenarios.PSAPLogin(ctx, scenarios.DefaultPSAPAccess())
	if err != nil {
		t.Fatal(err)
	}

	return logged
}

func setUpEmergencyTexts(ctx context.Context, t *testing.T) {
	t.Helper()

	var login struct {
		Token string `json:"token"`
	}

	if err := callSMSC(ctx, http.MethodPost, "", "/api/v1/auth/login", map[string]string{"email": smscAdminEmail, "password": smscAdminPassword}, &login); err != nil {
		t.Fatalf("log in to the SMSC: %v", err)
	}

	smscToken := login.Token

	esme := map[string]any{
		"system_id": emergencyTextESME, "user": smscAdminEmail, "password": emergencyTextESMEPassword,
		"allowed_networks": []string{scenarios.PSAPSIP + "/32"},
	}
	if err := callSMSC(ctx, http.MethodPost, smscToken, "/api/v1/esmes", esme, nil); err != nil {
		t.Fatalf("add Ella PSAP as an ESME of the SMSC: %v", err)
	}

	service := map[string]any{
		"name": "text-to-911", "numbers": []string{scenarios.EmergencyTextNumber}, "esmes": []string{emergencyTextESME},
		"bounce_back": "Text to 911 is not available. Please make a voice call to 911.",
	}
	if err := callSMSC(ctx, http.MethodPost, smscToken, "/api/v1/emergency/services", service, nil); err != nil {
		t.Fatalf("add the emergency text service of the SMSC: %v", err)
	}

	psap := initPSAP(ctx, t)

	smsc := map[string]any{
		"name": "ella-smsc", "addresses": []string{smscAddress() + ":2775"},
		"texts": map[string]string{"system_id": emergencyTextESME, "password": emergencyTextESMEPassword},
	}
	if err := psap.Do(ctx, http.MethodPost, "/api/v1/smscs", smsc, nil); err != nil {
		t.Fatalf("add the SMSC to Ella PSAP: %v", err)
	}

	deadline := time.Now().Add(time.Minute)

	for {
		var services struct {
			Items []struct {
				ESMEs []struct {
					Bound bool `json:"bound"`
				} `json:"esmes"`
			} `json:"items"`
		}

		err := callSMSC(ctx, http.MethodGet, smscToken, "/api/v1/emergency/services", nil, &services)
		if err == nil && len(services.Items) == 1 && len(services.Items[0].ESMEs) == 1 && services.Items[0].ESMEs[0].Bound {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("Ella PSAP did not bind to the SMSC: %+v, %v", services, err)
		}

		time.Sleep(time.Second)
	}
}
