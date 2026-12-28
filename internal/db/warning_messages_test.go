// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/pws"
)

func TestWarningMessageSerialNumbersIncrement(t *testing.T) {
	database := setupTestDB(t)
	ctx := context.Background()

	first := &db.WarningMessage{MessageIdentifier: 4370, Text: "a", RepetitionPeriod: 60, CreatedAt: 100}
	if err := database.CreateWarningMessage(ctx, first); err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := database.CancelWarningMessage(ctx, first.ID, 101); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	second := &db.WarningMessage{MessageIdentifier: 4370, Text: "b", RepetitionPeriod: 60, CreatedAt: 102}
	if err := database.CreateWarningMessage(ctx, second); err != nil {
		t.Fatalf("create: %v", err)
	}

	if pws.MessageCode(second.SerialNumber) != pws.MessageCode(first.SerialNumber)+1 {
		t.Fatalf("serial numbers %#x then %#x", first.SerialNumber, second.SerialNumber)
	}

	other := &db.WarningMessage{MessageIdentifier: 4371, Text: "c", RepetitionPeriod: 60, CreatedAt: 103}
	if err := database.CreateWarningMessage(ctx, other); err != nil {
		t.Fatalf("create: %v", err)
	}

	if pws.MessageCode(other.SerialNumber) != 0 {
		t.Fatalf("another message identifier starts at code %d", pws.MessageCode(other.SerialNumber))
	}
}

func TestWarningMessageCancel(t *testing.T) {
	database := setupTestDB(t)
	ctx := context.Background()

	w := &db.WarningMessage{
		MessageIdentifier: 4352, EmergencyUserAlert: true, Popup: true, NumberOfBroadcasts: 1, CreatedAt: 100,
		TrackingAreas: []db.WarningTrackingArea{{Mcc: "001", Mnc: "01", Tac: "000001"}},
	}
	if err := database.CreateWarningMessage(ctx, w); err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := database.CancelWarningMessage(ctx, w.ID, 200); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	if err := database.CancelWarningMessage(ctx, w.ID, 300); err != nil {
		t.Fatalf("second cancel: %v", err)
	}

	again, err := database.GetWarningMessage(ctx, w.ID)
	if err != nil || again.CancelledAt == nil || *again.CancelledAt != 300 {
		t.Fatalf("second cancel did not record its time: %+v, %v", again, err)
	}

	got, err := database.GetWarningMessage(ctx, w.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	if got.CancelledAt == nil || *got.CancelledAt != 300 {
		t.Fatalf("cancelled at = %v", got.CancelledAt)
	}

	if len(got.TrackingAreas) != 1 || got.TrackingAreas[0].Tac != "000001" {
		t.Fatalf("tracking areas = %+v", got.TrackingAreas)
	}

	if !got.EmergencyUserAlert || !got.Popup {
		t.Fatal("ETWS flags not stored")
	}

	if err := database.CancelWarningMessage(ctx, "missing", 1); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("cancel missing: %v", err)
	}

	list, err := database.ListWarningMessages(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %d, %v", len(list), err)
	}
}

func TestWarningMessageSerialSkipsActiveWarning(t *testing.T) {
	database := setupTestDB(t)
	ctx := context.Background()

	held := &db.WarningMessage{MessageIdentifier: 4355, RepetitionPeriod: 60, CreatedAt: 100}
	if err := database.CreateWarningMessage(ctx, held); err != nil {
		t.Fatalf("create: %v", err)
	}

	for i := range 255 {
		w := &db.WarningMessage{MessageIdentifier: 4355, RepetitionPeriod: 60, CreatedAt: int64(101 + i)}
		if err := database.CreateWarningMessage(ctx, w); err != nil {
			t.Fatalf("create %d: %v", i, err)
		}

		if err := database.CancelWarningMessage(ctx, w.ID, int64(101+i)); err != nil {
			t.Fatalf("cancel %d: %v", i, err)
		}
	}

	next := &db.WarningMessage{MessageIdentifier: 4355, RepetitionPeriod: 60, CreatedAt: 1000}
	if err := database.CreateWarningMessage(ctx, next); err != nil {
		t.Fatalf("create: %v", err)
	}

	if next.SerialNumber == held.SerialNumber {
		t.Fatalf("serial number %#x reused while the warning holding it is active", next.SerialNumber)
	}

	if pws.MessageCode(next.SerialNumber)&0xff != 1 {
		t.Fatalf("serial number %#x, want the code after the held one", next.SerialNumber)
	}
}
