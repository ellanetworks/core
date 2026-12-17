// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type warningTestResponse struct {
	ID                 string `json:"id"`
	MessageIdentifier  uint16 `json:"message_identifier"`
	SerialNumber       uint16 `json:"serial_number"`
	EmergencyUserAlert bool   `json:"emergency_user_alert"`
	Popup              bool   `json:"popup"`
	State              string `json:"state"`
	CancelledAt        string `json:"cancelled_at"`
}

func warningRequest(t *testing.T, client *http.Client, method, url, token, body string, out any) int {
	t.Helper()

	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}

	req, err := http.NewRequestWithContext(context.Background(), method, url, reader)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Authorization", "Bearer "+token)

	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = res.Body.Close() }()

	if out != nil {
		envelope := struct {
			Result any `json:"result"`
		}{Result: out}

		if err := json.NewDecoder(res.Body).Decode(&envelope); err != nil {
			t.Fatalf("decode: %v", err)
		}
	}

	return res.StatusCode
}

func TestWarningLifecycle(t *testing.T) {
	env, client, token := newAuthedTestEnv(t)
	base := env.Server.URL + "/api/v1/ran/warnings"

	var created struct {
		ID string `json:"id"`
	}

	status := warningRequest(t, client, "POST", base, token,
		`{"message_identifier":4352,"repetition_period":10,"tracking_areas":[{"mcc":"001","mnc":"01","tac":"000001"}]}`, &created)
	if status != http.StatusCreated || created.ID == "" {
		t.Fatalf("create: status %d, id %q", status, created.ID)
	}

	var got warningTestResponse
	if status := warningRequest(t, client, "GET", base+"/"+created.ID, token, "", &got); status != http.StatusOK {
		t.Fatalf("get: status %d", status)
	}

	if got.State != "active" || !got.EmergencyUserAlert || !got.Popup || got.SerialNumber>>14 != 1 {
		t.Fatalf("unexpected warning: %+v", got)
	}

	if status := warningRequest(t, client, "POST", base+"/"+created.ID+"/cancel", token, "", nil); status != http.StatusOK {
		t.Fatalf("cancel: status %d", status)
	}

	if status := warningRequest(t, client, "POST", base+"/"+created.ID+"/cancel", token, "", nil); status != http.StatusOK {
		t.Fatalf("second cancel: status %d", status)
	}

	var list []warningTestResponse
	if status := warningRequest(t, client, "GET", base, token, "", &list); status != http.StatusOK {
		t.Fatalf("list: status %d", status)
	}

	if len(list) != 1 || list[0].State != "cancelled" || list[0].CancelledAt == "" {
		t.Fatalf("unexpected list: %+v", list)
	}

	if status := warningRequest(t, client, "POST", base+"/missing/cancel", token, "", nil); status != http.StatusNotFound {
		t.Fatalf("cancel missing: status %d", status)
	}
}

func TestCreateWarningRejectsInvalidRequests(t *testing.T) {
	env, client, token := newAuthedTestEnv(t)
	base := env.Server.URL + "/api/v1/ran/warnings"

	cases := map[string]string{
		"unknown identifier":        `{"message_identifier":6000,"text":"x","repetition_period":10}`,
		"missing text":              `{"message_identifier":4370,"repetition_period":10}`,
		"flags on non-ETWS":         `{"message_identifier":4370,"text":"x","popup":true,"repetition_period":10}`,
		"zero period, many":         `{"message_identifier":4370,"text":"x","repetition_period":0,"number_of_broadcasts":2}`,
		"period too long":           `{"message_identifier":4370,"text":"x","repetition_period":131072}`,
		"bad tac":                   `{"message_identifier":4370,"text":"x","repetition_period":10,"tracking_areas":[{"mcc":"001","mnc":"01","tac":"1"}]}`,
		"text longer than 15 pages": `{"message_identifier":4370,"repetition_period":10,"text":"` + strings.Repeat("a", 1396) + `"}`,
	}

	for name, body := range cases {
		if status := warningRequest(t, client, "POST", base, token, body, nil); status != http.StatusBadRequest {
			t.Errorf("%s: status %d", name, status)
		}
	}
}

func TestReadOnlyUserCannotCreateWarning(t *testing.T) {
	env, client, token := newAuthedTestEnv(t)

	readOnlyToken, err := createUserAndLogin(env.Server.URL, token, "readonly@ellanetworks.com", RoleReadOnly, newTestClient(env.Server))
	if err != nil {
		t.Fatal(err)
	}

	base := env.Server.URL + "/api/v1/ran/warnings"

	if status := warningRequest(t, client, "POST", base, readOnlyToken, `{"message_identifier":4370,"text":"x","repetition_period":10}`, nil); status != http.StatusForbidden {
		t.Fatalf("create: status %d", status)
	}

	var list []warningTestResponse
	if status := warningRequest(t, client, "GET", base, readOnlyToken, "", &list); status != http.StatusOK {
		t.Fatalf("list: status %d", status)
	}
}
