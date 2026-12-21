// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package logger

import (
	"context"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/dbwriter"
)

type recordingDBWriter struct {
	radioEvents    []*dbwriter.RadioEvent
	attributions   []*dbwriter.RadioEventAttribution
	attributionErr error
}

func (w *recordingDBWriter) AttributeRadioEvents(_ context.Context, a *dbwriter.RadioEventAttribution) error {
	if w.attributionErr != nil {
		return w.attributionErr
	}

	w.attributions = append(w.attributions, a)

	return nil
}

func (w *recordingDBWriter) InsertRadioEvent(_ context.Context, e *dbwriter.RadioEvent) error {
	w.radioEvents = append(w.radioEvents, e)
	return nil
}

func (w *recordingDBWriter) InsertFlowReports(context.Context, []*dbwriter.FlowReport) error {
	return nil
}

func (w *recordingDBWriter) InsertAuditLog(context.Context, *dbwriter.AuditLog) error {
	return nil
}

func TestLogNetworkEventHonoursRadioEventSetting(t *testing.T) {
	previous := dbInstance

	t.Cleanup(func() {
		dbInstance = previous

		SetRadioEventsEnabled(true)
	})

	w := &recordingDBWriter{}
	dbInstance = w

	logEvent := func() {
		LogNetworkEvent(context.Background(), NGAPNetworkProtocol, "NGSetupRequest", DirectionInbound, "10.0.0.1:38412", "10.0.0.2:38412", "gnb", "ref", "1", []byte{0x00}, UEEvent{})
	}

	logEvent()

	if len(w.radioEvents) != 1 {
		t.Fatalf("stored %d radio events with the default setting, want 1", len(w.radioEvents))
	}

	SetRadioEventsEnabled(false)
	logEvent()

	if len(w.radioEvents) != 1 {
		t.Fatalf("stored %d radio events after disabling, want 1", len(w.radioEvents))
	}

	SetRadioEventsEnabled(true)
	logEvent()

	if len(w.radioEvents) != 2 {
		t.Fatalf("stored %d radio events after re-enabling, want 2", len(w.radioEvents))
	}
}

func TestLogNetworkEventCarriesSubscriber(t *testing.T) {
	previous := dbInstance

	t.Cleanup(func() { dbInstance = previous })

	w := &recordingDBWriter{}
	dbInstance = w

	at := time.UnixMilli(1_700_000_000_123)
	ranUE := int64(7)
	attribution := &dbwriter.RadioEventAttribution{RadioRef: "ref", RanUeID: 7, Since: 1_700_000_000_000, IMSI: "001010000000001"}

	LogNetworkEvent(context.Background(), NGAPNetworkProtocol, "DownlinkNASTransport", DirectionOutbound, "", "", "gnb", "ref", "1", []byte{0x00},
		UEEvent{At: at, IMSI: "001010000000001", RanUeID: &ranUE, Attributions: []*dbwriter.RadioEventAttribution{attribution}})

	if len(w.attributions) != 1 || w.attributions[0] != attribution {
		t.Fatalf("attributions = %v, want the one given", w.attributions)
	}

	if len(w.radioEvents) != 1 {
		t.Fatalf("stored %d radio events, want 1", len(w.radioEvents))
	}

	e := w.radioEvents[0]
	if e.IMSI != "001010000000001" || e.RanUeID == nil || *e.RanUeID != 7 || e.Timestamp != at.UnixMilli() {
		t.Fatalf("event = %+v, want imsi, RAN UE ID 7 and timestamp %d", e, at.UnixMilli())
	}
}

func TestRadioEventsStoredFollowsSetting(t *testing.T) {
	previous := dbInstance

	t.Cleanup(func() {
		dbInstance = previous

		SetRadioEventsEnabled(true)
	})

	dbInstance = &recordingDBWriter{}

	if !RadioEventsStored() {
		t.Fatal("RadioEventsStored = false with a database and events enabled")
	}

	SetRadioEventsEnabled(false)

	if RadioEventsStored() {
		t.Fatal("RadioEventsStored = true with events disabled")
	}

	SetRadioEventsEnabled(true)

	dbInstance = nil

	if RadioEventsStored() {
		t.Fatal("RadioEventsStored = true without a database")
	}
}

func TestLogNetworkEventReportsDroppedAttribution(t *testing.T) {
	previous := dbInstance

	t.Cleanup(func() { dbInstance = previous })

	w := &recordingDBWriter{attributionErr: dbwriter.ErrQueueFull}
	dbInstance = w

	dropped := 0
	attributions := []*dbwriter.RadioEventAttribution{
		{RadioRef: "ref", RanUeID: 7, Since: 1, Previous: "001010000000002"},
		{RadioRef: "ref", RanUeID: 7, Since: 1, IMSI: "001010000000001"},
	}

	LogNetworkEvent(context.Background(), NGAPNetworkProtocol, "DownlinkNASTransport", DirectionOutbound, "", "", "gnb", "ref", "1", []byte{0x00},
		UEEvent{IMSI: "001010000000001", Attributions: attributions, Unattributed: func() { dropped++ }})

	if dropped != 1 {
		t.Fatalf("Unattributed called %d times, want 1", dropped)
	}

	if len(w.radioEvents) != 1 {
		t.Fatalf("stored %d radio events, want the event despite the dropped attribution", len(w.radioEvents))
	}
}
