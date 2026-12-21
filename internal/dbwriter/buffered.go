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
	WriteRadioEvents(ctx context.Context, writes []RadioEventWrite) error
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
	if !b.enqueue(queuedEvent{
		attribution: attribution,
		link:        trace.SpanContextFromContext(ctx),
	}) {
		return ErrQueueFull
	}

	return nil
}

func (b *BufferedDBWriter) enqueue(queued queuedEvent) bool {
	b.pending.Add(1)

	select {
	case b.eventCh <- queued:
		return true
	default:
		b.pending.Add(-1)
		b.dropped.Add(1)

		return false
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

	writes := make([]RadioEventWrite, len(batch))

	for i, queued := range batch {
		writes[i] = RadioEventWrite{Event: queued.event, Attribution: queued.attribution}
	}

	if err := b.delegate.WriteRadioEvents(ctx, writes); err == nil {
		return
	} else if len(writes) == 1 {
		b.recordFailure(span, writes[0], err)

		return
	}

	for _, w := range writes {
		b.writeOne(ctx, span, w)
	}
}

func (b *BufferedDBWriter) writeOne(ctx context.Context, span trace.Span, w RadioEventWrite) {
	var err error

	if w.Attribution != nil {
		err = b.delegate.AttributeRadioEvents(ctx, w.Attribution)
	} else {
		err = b.delegate.InsertRadioEvent(ctx, w.Event)
	}

	if err != nil {
		b.recordFailure(span, w, err)
	}
}

func (b *BufferedDBWriter) recordFailure(span trace.Span, w RadioEventWrite, err error) {
	if w.Attribution != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "failed to attribute radio events")
		b.logger.Warn("failed to attribute buffered radio events", zap.Error(err))

		return
	}

	b.recordWriteError(span, w.Event, err)
}

func (b *BufferedDBWriter) recordWriteError(span trace.Span, event *RadioEvent, err error) {
	span.RecordError(err)
	span.SetStatus(codes.Error, "failed to insert radio event")

	b.logger.Warn("failed to insert buffered radio event",
		zap.String("message_type", event.MessageType),
		zap.Error(err),
	)
}
