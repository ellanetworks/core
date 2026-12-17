// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package client_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ellanetworks/core/client"
)

func TestListWarnings_Success(t *testing.T) {
	fake := &fakeRequester{
		response: &client.RequestResponse{
			StatusCode: 200,
			Headers:    http.Header{},
			Result:     []byte(`[{"id": "w-1", "message_identifier": 4370, "serial_number": 16384, "text": "Evacuate", "repetition_period": 60, "state": "active"}]`),
		},
	}
	clientObj := &client.Client{Requester: fake}

	warnings, err := clientObj.ListWarnings(context.Background())
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	if len(warnings) != 1 || warnings[0].ID != "w-1" || warnings[0].SerialNumber != 16384 || warnings[0].State != "active" {
		t.Fatalf("unexpected warnings: %+v", warnings)
	}

	if fake.lastOpts.Method != "GET" || fake.lastOpts.Path != "api/v1/ran/warnings" {
		t.Fatalf("unexpected request: %s %s", fake.lastOpts.Method, fake.lastOpts.Path)
	}
}

func TestGetWarning_Success(t *testing.T) {
	fake := &fakeRequester{
		response: &client.RequestResponse{
			StatusCode: 200,
			Headers:    http.Header{},
			Result:     []byte(`{"id": "w-1", "message_identifier": 4352, "emergency_user_alert": true, "popup": true, "state": "cancelled", "cancelled_at": "2026-12-14T00:00:00Z"}`),
		},
	}
	clientObj := &client.Client{Requester: fake}

	warning, err := clientObj.GetWarning(context.Background(), "w-1")
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	if warning.MessageIdentifier != 4352 || !warning.Popup || warning.CancelledAt == nil {
		t.Fatalf("unexpected warning: %+v", warning)
	}

	if fake.lastOpts.Path != "api/v1/ran/warnings/w-1" {
		t.Fatalf("unexpected path: %s", fake.lastOpts.Path)
	}
}

func TestCreateWarning_Success(t *testing.T) {
	fake := &fakeRequester{
		response: &client.RequestResponse{
			StatusCode: 201,
			Headers:    http.Header{},
			Result:     []byte(`{"message": "Warning created", "id": "w-1"}`),
		},
	}
	clientObj := &client.Client{Requester: fake}

	created, err := clientObj.CreateWarning(context.Background(), &client.CreateWarningOptions{
		MessageIdentifier: 4370,
		Text:              "Evacuate",
		RepetitionPeriod:  60,
		TrackingAreas:     []client.WarningTrackingArea{{Mcc: "001", Mnc: "01", Tac: "000001"}},
	})
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	if created.ID != "w-1" {
		t.Fatalf("unexpected id: %s", created.ID)
	}

	if fake.lastOpts.Method != "POST" || fake.lastOpts.Path != "api/v1/ran/warnings" {
		t.Fatalf("unexpected request: %s %s", fake.lastOpts.Method, fake.lastOpts.Path)
	}

	body, err := io.ReadAll(fake.lastOpts.Body)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(body), `"message_identifier":4370`) || strings.Contains(string(body), "popup") {
		t.Fatalf("unexpected body: %s", body)
	}
}

func TestCancelWarning_Success(t *testing.T) {
	fake := &fakeRequester{
		response: &client.RequestResponse{
			StatusCode: 200,
			Headers:    http.Header{},
			Result:     []byte(`{"message": "Warning cancelled"}`),
		},
	}
	clientObj := &client.Client{Requester: fake}

	if err := clientObj.CancelWarning(context.Background(), "w-1"); err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	if fake.lastOpts.Method != "POST" || fake.lastOpts.Path != "api/v1/ran/warnings/w-1/cancel" {
		t.Fatalf("unexpected request: %s %s", fake.lastOpts.Method, fake.lastOpts.Path)
	}
}
