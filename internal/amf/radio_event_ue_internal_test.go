// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package amf

import (
	"context"
	"testing"
	"time"

	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/dbwriter"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/nas"
	"github.com/ellanetworks/core/nas/fgs"
	"github.com/ellanetworks/core/ngap"
	"github.com/ellanetworks/core/sctp"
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
	amf    *AMF
	conn   *sctp.SCTPConn
	ueConn *UeConn
	ue     *UeContext
}

func newEventFixture(t *testing.T) *eventFixture {
	t.Helper()

	logger.SetDb(discardDBWriter{})
	t.Cleanup(func() { logger.SetDb(nil) })

	a := New(nil, nil, nil)
	conn := &sctp.SCTPConn{}

	ueConn, err := a.NewUeConn(&Radio{Conn: conn}, 7)
	if err != nil {
		t.Fatalf("NewUeConn: %v", err)
	}

	ue := NewUeContext()
	a.AttachUeConn(t.Context(), ue, ueConn)

	return &eventFixture{amf: a, conn: conn, ueConn: ueConn, ue: ue}
}

func (f *eventFixture) downlink(t *testing.T, ranID ngap.RANUENGAPID) []byte {
	t.Helper()

	b, err := downlinkNASTransportBytes(ngap.AMFUENGAPID(f.ueConn.AmfUeNgapID), ranID, []byte{0x7e, 0x00}, nil)
	if err != nil {
		t.Fatalf("build Downlink NAS Transport: %v", err)
	}

	return b
}

func (f *eventFixture) event(ctx context.Context, conn NGAPWriter, raw []byte) logger.UEEvent {
	return f.amf.radioEventUE(ctx, conn, "ref", raw, time.Now())
}

func mustSUPI(t *testing.T, imsi string) etsi.SUPI {
	t.Helper()

	supi, err := etsi.NewSUPIFromIMSI(imsi)
	if err != nil {
		t.Fatal(err)
	}

	return supi
}

func TestRadioEventUEBackfillsOnceFromConnectionStart(t *testing.T) {
	f := newEventFixture(t)
	opened := time.UnixMilli(1_700_000_000_000)
	f.ueConn.OpenedBy(WithConnOpenedAt(t.Context(), opened))

	raw := f.downlink(t, 7)

	ev := f.event(t.Context(), f.conn, raw)
	if ev.IMSI != "" || len(ev.Attributions) != 0 {
		t.Fatalf("event before identification = %+v, want untagged", ev)
	}

	if ev.RanUeID == nil || *ev.RanUeID != 7 {
		t.Fatalf("RAN UE ID = %v, want 7", ev.RanUeID)
	}

	f.ue.setClaimedSupi(mustSUPI(t, eventTestIMSI))

	ev = f.event(t.Context(), f.conn, raw)
	if ev.IMSI != eventTestIMSI {
		t.Fatalf("IMSI = %q, want the claimed %q", ev.IMSI, eventTestIMSI)
	}

	want := dbwriter.RadioEventAttribution{RadioRef: "ref", RanUeID: 7, Since: opened.UnixMilli(), IMSI: eventTestIMSI}
	if len(ev.Attributions) != 1 || *ev.Attributions[0] != want {
		t.Fatalf("attributions = %+v, want [%+v]", ev.Attributions, want)
	}

	if ev = f.event(t.Context(), f.conn, raw); ev.IMSI != eventTestIMSI || len(ev.Attributions) != 0 {
		t.Fatalf("second identified event = %+v, want tagged without a second backfill", ev)
	}
}

func TestRadioEventUEPrefersAuthenticatedSUPI(t *testing.T) {
	f := newEventFixture(t)
	f.ue.setClaimedSupi(mustSUPI(t, "001010000000002"))
	f.ue.SetSupi(mustSUPI(t, eventTestIMSI))

	if ev := f.event(t.Context(), f.conn, f.downlink(t, 7)); ev.IMSI != eventTestIMSI {
		t.Fatalf("IMSI = %q, want the authenticated %q", ev.IMSI, eventTestIMSI)
	}
}

func TestRadioEventUEIgnoresMismatchedConnection(t *testing.T) {
	f := newEventFixture(t)
	f.ue.SetSupi(mustSUPI(t, eventTestIMSI))

	if ev := f.event(t.Context(), &sctp.SCTPConn{}, f.downlink(t, 7)); ev.IMSI != "" {
		t.Fatalf("IMSI = %q for a message on another radio, want none", ev.IMSI)
	}

	if ev := f.event(t.Context(), f.conn, f.downlink(t, 8)); ev.IMSI != "" {
		t.Fatalf("IMSI = %q for an inconsistent RAN UE NGAP ID, want none", ev.IMSI)
	}
}

func TestRadioEventUEKeepsTagAfterContextDetached(t *testing.T) {
	f := newEventFixture(t)
	f.ue.SetSupi(mustSUPI(t, eventTestIMSI))

	raw := f.downlink(t, 7)
	f.event(t.Context(), f.conn, raw)

	f.ueConn.ue.Store(nil)

	if ev := f.event(t.Context(), f.conn, raw); ev.IMSI != eventTestIMSI {
		t.Fatalf("IMSI = %q after the UE context left the connection, want %q", ev.IMSI, eventTestIMSI)
	}
}

func TestRadioEventUETagsPaging(t *testing.T) {
	f := newEventFixture(t)

	ue := pagingTestUE(t)
	ue.SetSupi(mustSUPI(t, eventTestIMSI))

	paging, err := f.amf.buildPaging(pagingTestGuami(), ue)
	if err != nil {
		t.Fatalf("build Paging: %v", err)
	}

	raw, err := paging.Marshal()
	if err != nil {
		t.Fatalf("marshal Paging: %v", err)
	}

	if ev := f.event(withPagedUE(t.Context(), ue), f.conn, raw); ev.IMSI != eventTestIMSI || ev.RanUeID != nil {
		t.Fatalf("paging event = %+v, want IMSI %q and no RAN UE ID", ev, eventTestIMSI)
	}

	if ev := f.event(t.Context(), f.conn, raw); ev.IMSI != "" {
		t.Fatalf("paging without a paged UE tagged %q", ev.IMSI)
	}
}

func TestRadioEventUESkippedWhenEventsDisabled(t *testing.T) {
	f := newEventFixture(t)
	f.ue.SetSupi(mustSUPI(t, eventTestIMSI))

	logger.SetRadioEventsEnabled(false)
	t.Cleanup(func() { logger.SetRadioEventsEnabled(true) })

	if ev := f.event(t.Context(), f.conn, f.downlink(t, 7)); ev.IMSI != "" || ev.RanUeID != nil {
		t.Fatalf("event with radio events disabled = %+v, want empty", ev)
	}

	if f.ueConn.taggedIMSI.Load() != nil {
		t.Fatal("connection marked tagged while radio events were disabled")
	}
}

func TestRadioEventUETagsHandoverRequestAcknowledge(t *testing.T) {
	f := newEventFixture(t)
	f.ue.SetSupi(mustSUPI(t, eventTestIMSI))

	target, err := f.amf.NewUeConn(&Radio{Conn: &sctp.SCTPConn{}}, models.RanUeNgapIDUnspecified)
	if err != nil {
		t.Fatalf("NewUeConn: %v", err)
	}

	target.ue.Store(f.ue)

	raw, err := downlinkNASTransportBytes(ngap.AMFUENGAPID(target.AmfUeNgapID), 9, []byte{0x7e, 0x00}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if ev := f.amf.radioEventUE(t.Context(), target.Conn(), "target", raw, time.Now()); ev.IMSI != eventTestIMSI {
		t.Fatalf("IMSI = %q before the target's RAN UE NGAP ID is stored, want %q", ev.IMSI, eventTestIMSI)
	}
}

func TestRadioEventUEMovesTagOnIdentityChange(t *testing.T) {
	f := newEventFixture(t)
	f.ueConn.OpenedBy(WithConnOpenedAt(t.Context(), time.UnixMilli(100)))
	f.ue.setClaimedSupi(mustSUPI(t, eventTestIMSI))

	raw := f.downlink(t, 7)

	f.amf.radioEventUE(t.Context(), f.conn, "ref", raw, time.UnixMilli(100))

	if ev := f.amf.radioEventUE(t.Context(), f.conn, "ref", raw, time.UnixMilli(200)); ev.IMSI != eventTestIMSI {
		t.Fatalf("message presenting the new identity tagged %q, want %q until it is handled", ev.IMSI, eventTestIMSI)
	}

	const other = "001010000000002"

	f.ue.setClaimedSupi(mustSUPI(t, other))

	ev := f.amf.radioEventUE(t.Context(), f.conn, "ref", raw, time.UnixMilli(300))
	if ev.IMSI != other {
		t.Fatalf("IMSI = %q after the identity change, want %q", ev.IMSI, other)
	}

	want := []dbwriter.RadioEventAttribution{
		{RadioRef: "ref", RanUeID: 7, Since: 200, Previous: eventTestIMSI},
		{RadioRef: "ref", RanUeID: 7, Since: 200, IMSI: other},
	}

	if len(ev.Attributions) != len(want) {
		t.Fatalf("attributions = %+v, want %+v", ev.Attributions, want)
	}

	for i := range want {
		if *ev.Attributions[i] != want[i] {
			t.Fatalf("attribution %d = %+v, want %+v", i, *ev.Attributions[i], want[i])
		}
	}
}

func TestRadioEventUEUntagsWhenNewSUCIIsRejected(t *testing.T) {
	f := newEventFixture(t)
	f.ueConn.OpenedBy(WithConnOpenedAt(t.Context(), time.UnixMilli(100)))
	f.ue.SetSupi(mustSUPI(t, eventTestIMSI))

	raw := f.downlink(t, 7)

	f.amf.radioEventUE(t.Context(), f.conn, "ref", raw, time.UnixMilli(100))
	f.amf.radioEventUE(t.Context(), f.conn, "ref", raw, time.UnixMilli(200))

	f.ue.SetSUCI(&fgs.SUCI{Format: fgs.SUPIFormatIMSI, PLMN: nas.PLMN{MCC: "001", MNC: "01"}})

	ev := f.amf.radioEventUE(t.Context(), f.conn, "ref", raw, time.UnixMilli(300))

	untag := dbwriter.RadioEventAttribution{RadioRef: "ref", RanUeID: 7, Since: 200, Previous: eventTestIMSI}
	if ev.IMSI != "" || len(ev.Attributions) != 1 || *ev.Attributions[0] != untag {
		t.Fatalf("event after a new SUCI = %+v, want untagged with [%+v]", ev, untag)
	}

	if ev = f.amf.radioEventUE(t.Context(), f.conn, "ref", raw, time.UnixMilli(400)); ev.IMSI != "" || len(ev.Attributions) != 0 {
		t.Fatalf("event while the new SUCI is unresolved = %+v, want untagged", ev)
	}
}
