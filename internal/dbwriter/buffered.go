// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package dbwriter

import (
	"context"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

var tracer = otel.Tracer("ella-core/dbwriter")

const maxRadioEventBatch = 256

type BatchDBWriter interface {
	DBWriter
	InsertRadioEvents(ctx context.Context, radioEvents []*RadioEvent) error
}

type queuedEvent struct {
	event       *RadioEvent
	attribution *RadioEventAttribution
	link        trace.SpanContext
}

// BufferedDBWriter wraps a DBWriter and performs InsertRadioEvent calls
// asynchronously via a buffered channel. This prevents synchronous SQLite
// writes from blocking the NGAP processing path.
//
// InsertAuditLog is passed through synchronously since audit log inserts
// are infrequent (API mutations only) and not on the NGAP hot path.
type BufferedDBWriter struct {
	delegate BatchDBWriter
	logger   *zap.Logger
	eventCh  chan queuedEvent
	wg       sync.WaitGroup
	pending  atomic.Int64
	dropped  atomic.Uint64
}

// NewBufferedDBWriter creates a BufferedDBWriter that queues radio events
// in a channel of the given size and writes them in a background goroutine.
func NewBufferedDBWriter(delegate BatchDBWriter, bufferSize int, logger *zap.Logger) *BufferedDBWriter {
	b := &BufferedDBWriter{
		delegate: delegate,
		logger:   logger,
		eventCh:  make(chan queuedEvent, bufferSize),
	}
	b.wg.Add(1)

	go b.drainLoop()

	return b
}

// InsertRadioEvent enqueues the event for asynchronous insertion.
// If the buffer is full the event is dropped and counted.
func (b *BufferedDBWriter) InsertRadioEvent(ctx context.Context, radioEvent *RadioEvent) error {
	queued := queuedEvent{
		event: radioEvent,
		link:  trace.SpanContextFromContext(ctx),
	}

	b.enqueue(queued)

	return nil
}

func (b *BufferedDBWriter) AttributeRadioEvents(ctx context.Context, attribution *RadioEventAttribution) error {
	b.enqueue(queuedEvent{
		attribution: attribution,
		link:        trace.SpanContextFromContext(ctx),
	})

	return nil
}

func (b *BufferedDBWriter) enqueue(queued queuedEvent) {
	b.pending.Add(1)

	select {
	case b.eventCh <- queued:
	default:
		b.pending.Add(-1)
		b.dropped.Add(1)
	}
}

// InsertAuditLog is forwarded synchronously to the underlying writer.
func (b *BufferedDBWriter) InsertAuditLog(ctx context.Context, auditLog *AuditLog) error {
	return b.delegate.InsertAuditLog(ctx, auditLog)
}

// InsertFlowReports is forwarded synchronously to the underlying writer.
func (b *BufferedDBWriter) InsertFlowReports(ctx context.Context, flowReports []*FlowReport) error {
	return b.delegate.InsertFlowReports(ctx, flowReports)
}

// Stop closes the event channel and blocks until all queued events have
// been written or the context expires. Call this during graceful shutdown
// before closing the DB.
func (b *BufferedDBWriter) Stop(ctx context.Context) {
	close(b.eventCh)

	done := make(chan struct{})

	go func() {
		b.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
		b.logger.Warn("buffered writer drain timed out, some events may be lost")
	}
}

// drainLoop reads events from the channel and writes them to the database.
func (b *BufferedDBWriter) drainLoop() {
	defer b.wg.Done()

	batch := make([]queuedEvent, 0, maxRadioEventBatch)

	for queued := range b.eventCh {
		batch = append(batch[:0], queued)

	fill:
		for len(batch) < maxRadioEventBatch {
			select {
			case next, ok := <-b.eventCh:
				if !ok {
					break fill
				}

				batch = append(batch, next)
			default:
				break fill
			}
		}

		b.writeBatch(batch)
		b.pending.Add(-int64(len(batch)))
	}
}

func (b *BufferedDBWriter) Pending() int64 {
	return b.pending.Load()
}

func (b *BufferedDBWriter) Dropped() uint64 {
	return b.dropped.Load()
}

func (b *BufferedDBWriter) writeBatch(batch []queuedEvent) {
	ctx := context.Background()
	span := trace.SpanFromContext(ctx)

	var links []trace.Link

	for _, queued := range batch {
		if queued.link.IsValid() {
			links = append(links, trace.Link{SpanContext: queued.link})
		}
	}

	if len(links) > 0 {
		ctx, span = tracer.Start(ctx, "dbwriter/insert_radio_event",
			trace.WithSpanKind(trace.SpanKindInternal),
			trace.WithLinks(links...),
		)
		defer span.End()
	}

	events := make([]*RadioEvent, 0, len(batch))

	for _, queued := range batch {
		if queued.attribution == nil {
			events = append(events, queued.event)
			continue
		}

		b.insertEvents(ctx, span, events)
		events = nil

		if err := b.delegate.AttributeRadioEvents(ctx, queued.attribution); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "failed to attribute radio events")
			b.logger.Warn("failed to attribute buffered radio events", zap.Error(err))
		}
	}

	b.insertEvents(ctx, span, events)
}

func (b *BufferedDBWriter) insertEvents(ctx context.Context, span trace.Span, events []*RadioEvent) {
	if len(events) == 0 {
		return
	}

	err := b.delegate.InsertRadioEvents(ctx, events)
	if err == nil {
		return
	}

	if len(events) > 1 {
		for _, event := range events {
			b.writeOne(ctx, span, event)
		}

		return
	}

	b.recordWriteError(span, events[0], err)
}

func (b *BufferedDBWriter) writeOne(ctx context.Context, span trace.Span, event *RadioEvent) {
	if err := b.delegate.InsertRadioEvent(ctx, event); err != nil {
		b.recordWriteError(span, event, err)
	}
}

func (b *BufferedDBWriter) recordWriteError(span trace.Span, event *RadioEvent, err error) {
	span.RecordError(err)
	span.SetStatus(codes.Error, "failed to insert radio event")

	b.logger.Warn("failed to insert buffered radio event",
		zap.String("message_type", event.MessageType),
		zap.Error(err),
	)
}
