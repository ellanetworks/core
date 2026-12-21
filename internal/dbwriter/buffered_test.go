// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package dbwriter_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/dbwriter"
	"go.uber.org/zap"
)

type fakeDBWriter struct {
	mu           sync.Mutex
	ops          []string
	attributions []*dbwriter.RadioEventAttribution
	radioEvents  []*dbwriter.RadioEvent
	auditLogs    []*dbwriter.AuditLog
	flowReports  []*dbwriter.FlowReport
	insertErr    error
	insertDelay  time.Duration
	batchErr     error
	batchSizes   []int
}

func (f *fakeDBWriter) WriteRadioEvents(ctx context.Context, writes []dbwriter.RadioEventWrite) error {
	f.mu.Lock()
	f.batchSizes = append(f.batchSizes, len(writes))
	batchErr := f.batchErr
	f.mu.Unlock()

	if batchErr != nil && len(writes) > 1 {
		return batchErr
	}

	for _, w := range writes {
		var err error
		if w.Attribution != nil {
			err = f.AttributeRadioEvents(ctx, w.Attribution)
		} else {
			err = f.InsertRadioEvent(ctx, w.Event)
		}

		if err != nil {
			return err
		}
	}

	return nil
}

func (f *fakeDBWriter) InsertRadioEvent(_ context.Context, event *dbwriter.RadioEvent) error {
	if f.insertDelay > 0 {
		time.Sleep(f.insertDelay)
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.insertErr != nil {
		return f.insertErr
	}

	f.radioEvents = append(f.radioEvents, event)
	f.ops = append(f.ops, "insert:"+event.MessageType)

	return nil
}

func (f *fakeDBWriter) AttributeRadioEvents(_ context.Context, a *dbwriter.RadioEventAttribution) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.attributions = append(f.attributions, a)
	f.ops = append(f.ops, "attribute:"+a.IMSI)

	return nil
}

func (f *fakeDBWriter) InsertAuditLog(_ context.Context, log *dbwriter.AuditLog) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.auditLogs = append(f.auditLogs, log)

	return nil
}

func (f *fakeDBWriter) InsertFlowReports(_ context.Context, flows []*dbwriter.FlowReport) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.flowReports = append(f.flowReports, flows...)

	return nil
}

func (f *fakeDBWriter) radioEventCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.radioEvents)
}

func TestBufferedDBWriter_EventsAreWrittenAsynchronously(t *testing.T) {
	fake := &fakeDBWriter{}
	buf := dbwriter.NewBufferedDBWriter(fake, 100, zap.NewNop())

	for i := 0; i < 10; i++ {
		err := buf.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
			MessageType: "InitialUEMessage",
			Protocol:    "NGAP",
		})
		if err != nil {
			t.Fatalf("InsertRadioEvent returned error: %v", err)
		}
	}

	buf.Stop(context.Background())

	if got := fake.radioEventCount(); got != 10 {
		t.Fatalf("expected 10 events written, got %d", got)
	}
}

func TestBufferedDBWriter_StopDrainsRemainingEvents(t *testing.T) {
	fake := &fakeDBWriter{insertDelay: 1 * time.Millisecond}
	buf := dbwriter.NewBufferedDBWriter(fake, 100, zap.NewNop())

	for i := 0; i < 50; i++ {
		_ = buf.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
			MessageType: "UplinkNASTransport",
		})
	}

	buf.Stop(context.Background())

	if got := fake.radioEventCount(); got != 50 {
		t.Fatalf("expected all 50 events flushed on Stop, got %d", got)
	}
}

func TestBufferedDBWriter_DropsWhenBufferFull(t *testing.T) {
	fake := &fakeDBWriter{insertDelay: 50 * time.Millisecond}
	buf := dbwriter.NewBufferedDBWriter(fake, 5, zap.NewNop())

	for i := 0; i < 20; i++ {
		_ = buf.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
			MessageType: "UEContextReleaseRequest",
		})
	}

	buf.Stop(context.Background())

	got := fake.radioEventCount()
	if got >= 20 {
		t.Fatalf("expected some events to be dropped, but all %d were written", got)
	}

	if got == 0 {
		t.Fatal("expected at least some events to be written")
	}
}

func TestBufferedDBWriter_InsertErrorDoesNotBlock(t *testing.T) {
	fake := &fakeDBWriter{insertErr: errors.New("disk full")}
	buf := dbwriter.NewBufferedDBWriter(fake, 10, zap.NewNop())

	_ = buf.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
		MessageType: "NGSetupRequest",
	})

	buf.Stop(context.Background())
}

func TestBufferedDBWriter_AuditLogIsSynchronous(t *testing.T) {
	fake := &fakeDBWriter{}
	buf := dbwriter.NewBufferedDBWriter(fake, 10, zap.NewNop())

	err := buf.InsertAuditLog(context.Background(), &dbwriter.AuditLog{
		ID:     "01900000-0000-7000-8000-000000000001",
		Action: "create_subscriber",
		Actor:  "admin",
	})
	if err != nil {
		t.Fatalf("InsertAuditLog returned error: %v", err)
	}

	if len(fake.auditLogs) != 1 {
		t.Fatalf("expected 1 audit log written synchronously, got %d", len(fake.auditLogs))
	}

	buf.Stop(context.Background())
}

func TestBufferedDBWriter_ReturnsNilErrorOnInsert(t *testing.T) {
	fake := &fakeDBWriter{}

	buf := dbwriter.NewBufferedDBWriter(fake, 10, zap.NewNop())
	defer buf.Stop(context.Background())

	err := buf.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{
		MessageType: "InitialUEMessage",
	})
	if err != nil {
		t.Fatalf("expected nil error from buffered InsertRadioEvent, got: %v", err)
	}
}

func TestBufferedDBWriter_CountsDrops(t *testing.T) {
	fake := &fakeDBWriter{insertDelay: 50 * time.Millisecond}
	buf := dbwriter.NewBufferedDBWriter(fake, 1, zap.NewNop())

	const sent = 50

	for range sent {
		_ = buf.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{MessageType: "InitialUEMessage"})
	}

	buf.Stop(context.Background())

	written := fake.radioEventCount()

	if dropped := buf.Dropped(); dropped == 0 || int(dropped)+written != sent {
		t.Fatalf("dropped = %d, written = %d, want dropped > 0 and dropped + written = %d", dropped, written, sent)
	}

	if buf.Pending() != 0 {
		t.Fatalf("pending = %d after Stop, want 0", buf.Pending())
	}
}

func TestBufferedDBWriter_BatchesQueuedEvents(t *testing.T) {
	fake := &fakeDBWriter{insertDelay: time.Millisecond}
	buf := dbwriter.NewBufferedDBWriter(fake, 1000, zap.NewNop())

	const sent = 600

	for range sent {
		_ = buf.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{MessageType: "UplinkNASTransport"})
	}

	buf.Stop(context.Background())

	if got := fake.radioEventCount(); got != sent {
		t.Fatalf("written = %d, want %d", got, sent)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()

	largest := 0

	for _, n := range fake.batchSizes {
		if n > 256 {
			t.Fatalf("batch of %d exceeds the 256-event cap", n)
		}

		largest = max(largest, n)
	}

	if largest < 2 || len(fake.batchSizes) >= sent {
		t.Fatalf("batch sizes %v: queued events were not grouped", fake.batchSizes)
	}
}

func TestBufferedDBWriter_FailedBatchFallsBackToSingleInserts(t *testing.T) {
	fake := &fakeDBWriter{insertDelay: time.Millisecond, batchErr: errors.New("one bad row")}
	buf := dbwriter.NewBufferedDBWriter(fake, 100, zap.NewNop())

	for range 20 {
		_ = buf.InsertRadioEvent(context.Background(), &dbwriter.RadioEvent{MessageType: "NGSetupRequest"})
	}

	buf.Stop(context.Background())

	if got := fake.radioEventCount(); got != 20 {
		t.Fatalf("written = %d after a failed batch, want every event inserted on its own", got)
	}
}

func TestBufferedDBWriter_AttributionKeepsQueueOrder(t *testing.T) {
	fake := &fakeDBWriter{insertDelay: 5 * time.Millisecond}
	buf := dbwriter.NewBufferedDBWriter(fake, 100, zap.NewNop())

	ctx := context.Background()

	for round := 0; round < 3; round++ {
		_ = buf.InsertRadioEvent(ctx, &dbwriter.RadioEvent{MessageType: "InitialUEMessage"})
		_ = buf.InsertRadioEvent(ctx, &dbwriter.RadioEvent{MessageType: "DownlinkNASTransport"})
		_ = buf.AttributeRadioEvents(ctx, &dbwriter.RadioEventAttribution{IMSI: "001010000000001"})
		_ = buf.InsertRadioEvent(ctx, &dbwriter.RadioEvent{MessageType: "UplinkNASTransport"})
	}

	buf.Stop(ctx)

	want := []string{}
	for round := 0; round < 3; round++ {
		want = append(want, "insert:InitialUEMessage", "insert:DownlinkNASTransport", "attribute:001010000000001", "insert:UplinkNASTransport")
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()

	if len(fake.ops) != len(want) {
		t.Fatalf("ops = %v, want %v", fake.ops, want)
	}

	for i := range want {
		if fake.ops[i] != want[i] {
			t.Fatalf("ops = %v, want %v", fake.ops, want)
		}
	}

	if buf.Pending() != 0 {
		t.Fatalf("pending = %d after Stop, want 0", buf.Pending())
	}
}

func TestBufferedDBWriter_AttributionReportsFullQueue(t *testing.T) {
	fake := &fakeDBWriter{insertDelay: 50 * time.Millisecond}
	buf := dbwriter.NewBufferedDBWriter(fake, 1, zap.NewNop())

	ctx := context.Background()

	var full bool

	for range 20 {
		if err := buf.AttributeRadioEvents(ctx, &dbwriter.RadioEventAttribution{IMSI: "001010000000001"}); errors.Is(err, dbwriter.ErrQueueFull) {
			full = true

			break
		}

		_ = buf.InsertRadioEvent(ctx, &dbwriter.RadioEvent{MessageType: "UplinkNASTransport"})
	}

	buf.Stop(ctx)

	if !full {
		t.Fatal("AttributeRadioEvents never reported a full queue")
	}
}
