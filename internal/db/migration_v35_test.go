// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"testing"

	"github.com/ellanetworks/core/internal/dbwriter"
)

const eventIMSI = "001010000000001"

func TestMigrationV35TagsRadioEventsWithSubscriber(t *testing.T) {
	ctx := context.Background()
	d := newDatabaseAtVersion(t, 34)

	if _, err := d.PlainDB().ExecContext(ctx,
		"INSERT INTO network_logs (timestamp, protocol, message_type, direction, local_address, remote_address, radio_name, radio_ref, raw, details) VALUES (1, 'NGAP', 'InitialUEMessage', 'inbound', '', '', 'gnb', 'ref', x'01', '')"); err != nil {
		t.Fatalf("insert at v34: %v", err)
	}

	migrateTestDatabase(t, d, SchemaVersion())

	old, total, err := d.ListRadioEvents(ctx, 1, 10, nil)
	if err != nil || total != 1 {
		t.Fatalf("list after migrating: total %d, err %v, want 1", total, err)
	}

	if old[0].IMSI != "" || old[0].RanUeID != nil {
		t.Fatalf("pre-v35 event = %+v, want no subscriber and no RAN UE ID", old[0])
	}
}

func TestAttributeRadioEventsBackfillsOneConnection(t *testing.T) {
	ctx := context.Background()
	d := newDatabaseAtVersion(t, SchemaVersion())

	const (
		ref   = "gNB:001-01:000001@32"
		other = "gNB:001-01:000002@32"
		imsi  = "001010000000001"
		taken = "001010000000002"
	)

	ranUE := func(v int64) *int64 { return &v }

	events := []*dbwriter.RadioEvent{
		{Timestamp: 100, MessageType: "PreviousConnection", RadioRef: ref, RanUeID: ranUE(7)},
		{Timestamp: 200, MessageType: "InitialUEMessage", RadioRef: ref, RanUeID: ranUE(7)},
		{Timestamp: 205, MessageType: "OtherRadio", RadioRef: other, RanUeID: ranUE(7)},
		{Timestamp: 205, MessageType: "OtherConnection", RadioRef: ref, RanUeID: ranUE(8)},
		{Timestamp: 205, MessageType: "AlreadyTagged", RadioRef: ref, RanUeID: ranUE(7), IMSI: taken},
		{Timestamp: 205, MessageType: "NGSetupRequest", RadioRef: ref},
		{Timestamp: 210, MessageType: "DownlinkNASTransport", RadioRef: ref, RanUeID: ranUE(7), IMSI: imsi},
	}

	for _, e := range events {
		e.Protocol, e.Direction, e.Raw = "NGAP", "inbound", []byte{1}
	}

	if err := d.InsertRadioEvents(ctx, events); err != nil {
		t.Fatalf("insert: %v", err)
	}

	if err := d.AttributeRadioEvents(ctx, &dbwriter.RadioEventAttribution{RadioRef: ref, RanUeID: 7, Since: 200, IMSI: imsi}); err != nil {
		t.Fatalf("attribute: %v", err)
	}

	all, _, err := d.ListRadioEvents(ctx, 1, 20, nil)
	if err != nil {
		t.Fatalf("list: %v", err)
	}

	want := map[string]string{
		"PreviousConnection":   "",
		"InitialUEMessage":     imsi,
		"OtherRadio":           "",
		"OtherConnection":      "",
		"AlreadyTagged":        taken,
		"NGSetupRequest":       "",
		"DownlinkNASTransport": imsi,
	}

	for _, e := range all {
		if e.IMSI != want[e.MessageType] {
			t.Errorf("%s: imsi %q, want %q", e.MessageType, e.IMSI, want[e.MessageType])
		}
	}

	filter := imsi

	got, total, err := d.ListRadioEvents(ctx, 1, 20, &RadioEventFilters{IMSI: &filter})
	if err != nil || total != 2 || len(got) != 2 {
		t.Fatalf("filter by subscriber: %d of total %d, err %v, want 2", len(got), total, err)
	}

	if got[0].MessageType != "DownlinkNASTransport" || got[1].MessageType != "InitialUEMessage" {
		t.Fatalf("filtered events = %s, %s, want newest first", got[0].MessageType, got[1].MessageType)
	}

	if got[1].RanUeID == nil || *got[1].RanUeID != 7 {
		t.Fatalf("RAN UE ID = %v, want 7", got[1].RanUeID)
	}

	byID, err := d.GetRadioEventByID(ctx, got[1].ID)
	if err != nil || byID.IMSI != imsi {
		t.Fatalf("GetRadioEventByID = %+v, %v, want imsi %q", byID, err, imsi)
	}
}

func TestRadioEventsBeforeMigrationV35(t *testing.T) {
	ctx := context.Background()
	d := newDatabaseAtVersion(t, 34)

	ranUE := int64(7)
	event := &dbwriter.RadioEvent{Timestamp: 100, Protocol: "NGAP", MessageType: "InitialUEMessage", Direction: "inbound", RadioRef: "ref", Raw: []byte{1}, IMSI: eventIMSI, RanUeID: &ranUE}

	if err := d.InsertRadioEvent(ctx, event); err != nil {
		t.Fatalf("insert one: %v", err)
	}

	if err := d.InsertRadioEvents(ctx, []*dbwriter.RadioEvent{event, event}); err != nil {
		t.Fatalf("insert batch: %v", err)
	}

	if err := d.AttributeRadioEvents(ctx, &dbwriter.RadioEventAttribution{RadioRef: "ref", RanUeID: 7, Since: 0, IMSI: eventIMSI}); err != nil {
		t.Fatalf("attribute: %v", err)
	}

	all, total, err := d.ListRadioEvents(ctx, 1, 10, nil)
	if err != nil || total != 3 {
		t.Fatalf("list: total %d, err %v, want 3", total, err)
	}

	if all[0].IMSI != "" || all[0].RanUeID != nil {
		t.Fatalf("event = %+v, want no subscriber before v35", all[0])
	}

	if _, err := d.GetRadioEventByID(ctx, all[0].ID); err != nil {
		t.Fatalf("get: %v", err)
	}

	filter := eventIMSI

	if got, total, err := d.ListRadioEvents(ctx, 1, 10, &RadioEventFilters{IMSI: &filter}); err != nil || total != 0 || len(got) != 0 {
		t.Fatalf("filter by subscriber: %d of %d, err %v, want none", len(got), total, err)
	}
}

func TestWriteRadioEventsUntagsFromIdentityChange(t *testing.T) {
	ctx := context.Background()
	d := newDatabaseAtVersion(t, SchemaVersion())

	const (
		ref   = "eNB:001-01:000001"
		first = "001010000000001"
		next  = "001010000000002"
	)

	ranUE := func(v int64) *int64 { return &v }

	event := func(ts int64, msg, imsi string, ran int64) dbwriter.RadioEventWrite {
		return dbwriter.RadioEventWrite{Event: &dbwriter.RadioEvent{Timestamp: ts, Protocol: "S1AP", MessageType: msg, Direction: "inbound", RadioRef: ref, RanUeID: ranUE(ran), IMSI: imsi, Raw: []byte{1}}}
	}

	writes := []dbwriter.RadioEventWrite{
		event(100, "InitialUEMessage", first, 7),
		event(200, "IdentityResponse", first, 7),
		event(200, "OtherConnection", first, 8),
		{Attribution: &dbwriter.RadioEventAttribution{RadioRef: ref, RanUeID: 7, Since: 200, Previous: first}},
		event(300, "AuthenticationRequest", "", 7),
		{Attribution: &dbwriter.RadioEventAttribution{RadioRef: ref, RanUeID: 7, Since: 200, IMSI: next}},
		event(400, "SecurityModeCommand", next, 7),
	}

	if err := d.WriteRadioEvents(ctx, writes); err != nil {
		t.Fatalf("write: %v", err)
	}

	all, _, err := d.ListRadioEvents(ctx, 1, 20, nil)
	if err != nil {
		t.Fatalf("list: %v", err)
	}

	want := map[string]string{
		"InitialUEMessage":      first,
		"IdentityResponse":      next,
		"OtherConnection":       first,
		"AuthenticationRequest": next,
		"SecurityModeCommand":   next,
	}

	for _, e := range all {
		if e.IMSI != want[e.MessageType] {
			t.Errorf("%s: imsi %q, want %q", e.MessageType, e.IMSI, want[e.MessageType])
		}
	}
}
