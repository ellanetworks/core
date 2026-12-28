// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package mme

import (
	"context"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/dbwriter"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/s1ap"
)

type discardDBWriter struct{}

func (discardDBWriter) InsertRadioEvent(context.Context, *dbwriter.RadioEvent) error { return nil }

func (discardDBWriter) AttributeRadioEvents(context.Context, *dbwriter.RadioEventAttribution) error {
	return nil
}

func (discardDBWriter) InsertFlowReports(context.Context, []*dbwriter.FlowReport) error { return nil }

func (discardDBWriter) InsertAuditLog(context.Context, *dbwriter.AuditLog) error { return nil }

const eventTestIMSI = "001010000000001"

type eventFixture struct {
	mme  *MME
	conn *captureConn
	c    *UeConn
	ue   *UeContext
}

func newEventFixture(t *testing.T) *eventFixture {
	t.Helper()

	logger.SetDb(discardDBWriter{})
	t.Cleanup(func() { logger.SetDb(nil) })

	m := newTestMME(t)
	conn := &captureConn{}
	c := m.NewUeConn(conn, 7)
	ue := NewUeContext()
	m.AttachUeConn(t.Context(), ue, c)

	return &eventFixture{mme: m, conn: conn, c: c, ue: ue}
}

func (f *eventFixture) downlink(t *testing.T, enbID s1ap.ENBUES1APID) []byte {
	t.Helper()

	b, err := downlinkNASTransportBytes(f.c.MMEUES1APID, enbID, []byte{0x07, 0x00})
	if err != nil {
		t.Fatalf("build Downlink NAS Transport: %v", err)
	}

	return b
}

func (f *eventFixture) event(ctx context.Context, conn S1APWriter, raw []byte) logger.UEEvent {
	return f.mme.radioEventUE(ctx, conn, "ref", raw, time.Now())
}

func TestRadioEventUEWaitsForKnownSubscriber(t *testing.T) {
	f := newEventFixture(t)
	opened := time.UnixMilli(1_700_000_000_000)
	f.c.OpenedBy(WithConnOpenedAt(t.Context(), opened))

	raw := f.downlink(t, 7)

	f.mme.SetIMSI(f.ue, eventTestIMSI)

	if ev := f.event(t.Context(), f.conn, raw); ev.IMSI != "" || len(ev.Attributions) != 0 {
		t.Fatalf("event for an IMSI not yet known to the HSS = %+v, want untagged", ev)
	}

	if ev := f.event(t.Context(), f.conn, raw); ev.RanUeID == nil || *ev.RanUeID != 7 {
		t.Fatalf("RAN UE ID = %v, want 7", ev.RanUeID)
	}

	f.ue.MarkSubscriberKnown()

	ev := f.event(t.Context(), f.conn, raw)
	if ev.IMSI != eventTestIMSI {
		t.Fatalf("IMSI = %q, want %q", ev.IMSI, eventTestIMSI)
	}

	want := dbwriter.RadioEventAttribution{RadioRef: "ref", RanUeID: 7, Since: opened.UnixMilli(), IMSI: eventTestIMSI}
	if len(ev.Attributions) != 1 || *ev.Attributions[0] != want {
		t.Fatalf("attributions = %+v, want [%+v]", ev.Attributions, want)
	}

	if ev = f.event(t.Context(), f.conn, raw); ev.IMSI != eventTestIMSI || len(ev.Attributions) != 0 {
		t.Fatalf("second identified event = %+v, want tagged without a second backfill", ev)
	}
}

func TestRadioEventUEForgetsKnownSubscriberOnNewIMSI(t *testing.T) {
	f := newEventFixture(t)
	f.mme.SetIMSI(f.ue, eventTestIMSI)
	f.ue.MarkSubscriberKnown()

	f.mme.SetIMSI(f.ue, eventTestIMSI)

	if got := f.ue.eventIMSI(); got != eventTestIMSI {
		t.Fatalf("IMSI after the same identity = %q, want %q", got, eventTestIMSI)
	}

	f.mme.SetIMSI(f.ue, "001010000000002")

	if got := f.ue.eventIMSI(); got != "" {
		t.Fatalf("IMSI after a new unverified identity = %q, want none", got)
	}
}

func TestRadioEventUEIgnoresMismatchedConnection(t *testing.T) {
	f := newEventFixture(t)
	f.ue.SetSupi(mustSUPI(eventTestIMSI))

	if ev := f.event(t.Context(), &captureConn{}, f.downlink(t, 7)); ev.IMSI != "" {
		t.Fatalf("IMSI = %q for a message on another radio, want none", ev.IMSI)
	}

	if ev := f.event(t.Context(), f.conn, f.downlink(t, 8)); ev.IMSI != "" {
		t.Fatalf("IMSI = %q for an inconsistent eNB UE S1AP ID, want none", ev.IMSI)
	}
}

func TestRadioEventUETagsPaging(t *testing.T) {
	f := newEventFixture(t)
	ue := idleRegisteredUE(t, f.mme)
	ue.MarkSubscriberKnown()

	paging, err := f.mme.buildPaging(t.Context(), ue)
	if err != nil {
		t.Fatalf("build Paging: %v", err)
	}

	raw, err := paging.Marshal()
	if err != nil {
		t.Fatalf("marshal Paging: %v", err)
	}

	want := ue.eventIMSI()
	if want == "" {
		t.Fatal("paged UE has no known IMSI")
	}

	if ev := f.event(withPagedUE(t.Context(), ue), f.conn, raw); ev.IMSI != want || ev.RanUeID != nil {
		t.Fatalf("paging event = %+v, want IMSI %q and no RAN UE ID", ev, want)
	}

	if ev := f.event(t.Context(), f.conn, raw); ev.IMSI != "" {
		t.Fatalf("paging without a paged UE tagged %q", ev.IMSI)
	}
}

func TestRadioEventUETagsHandoverRequestAcknowledge(t *testing.T) {
	f := newEventFixture(t)
	f.ue.SetSupi(mustSUPI(eventTestIMSI))

	targetRadio := &captureConn{}
	target := f.mme.NewUeConn(targetRadio, enbUES1APIDUnspecified)
	target.ue.Store(f.ue)

	raw, err := downlinkNASTransportBytes(target.MMEUES1APID, 9, []byte{0x07, 0x00})
	if err != nil {
		t.Fatal(err)
	}

	if ev := f.mme.radioEventUE(t.Context(), targetRadio, "target", raw, time.Now()); ev.IMSI != eventTestIMSI {
		t.Fatalf("IMSI = %q before the target's eNB UE S1AP ID is stored, want %q", ev.IMSI, eventTestIMSI)
	}
}

func TestRadioEventUEUntagsOnIdentityChange(t *testing.T) {
	f := newEventFixture(t)
	f.c.OpenedBy(WithConnOpenedAt(t.Context(), time.UnixMilli(100)))
	f.mme.SetIMSI(f.ue, eventTestIMSI)
	f.ue.MarkSubscriberKnown()

	raw := f.downlink(t, 7)

	f.mme.radioEventUE(t.Context(), f.conn, "ref", raw, time.UnixMilli(100))
	f.mme.radioEventUE(t.Context(), f.conn, "ref", raw, time.UnixMilli(200))

	const other = "001010000000002"

	f.mme.SetIMSI(f.ue, other)

	ev := f.mme.radioEventUE(t.Context(), f.conn, "ref", raw, time.UnixMilli(300))
	if ev.IMSI != "" {
		t.Fatalf("IMSI = %q before the new subscriber is known, want none", ev.IMSI)
	}

	untag := dbwriter.RadioEventAttribution{RadioRef: "ref", RanUeID: 7, Since: 200, Previous: eventTestIMSI}
	if len(ev.Attributions) != 1 || *ev.Attributions[0] != untag {
		t.Fatalf("attributions = %+v, want [%+v]", ev.Attributions, untag)
	}

	f.ue.MarkSubscriberKnown()

	ev = f.mme.radioEventUE(t.Context(), f.conn, "ref", raw, time.UnixMilli(400))

	backfill := dbwriter.RadioEventAttribution{RadioRef: "ref", RanUeID: 7, Since: 200, IMSI: other}
	if ev.IMSI != other || len(ev.Attributions) != 1 || *ev.Attributions[0] != backfill {
		t.Fatalf("event once known = %+v, want IMSI %q and [%+v]", ev, other, backfill)
	}
}

func TestRadioEventUEUnknownNewIdentityStaysUntagged(t *testing.T) {
	f := newEventFixture(t)
	f.mme.SetIMSI(f.ue, eventTestIMSI)
	f.ue.MarkSubscriberKnown()

	raw := f.downlink(t, 7)
	f.event(t.Context(), f.conn, raw)

	f.mme.SetIMSI(f.ue, "001010000000002")

	for range 2 {
		if ev := f.event(t.Context(), f.conn, raw); ev.IMSI != "" {
			t.Fatalf("IMSI = %q for an unverified new identity, want none", ev.IMSI)
		}
	}
}
