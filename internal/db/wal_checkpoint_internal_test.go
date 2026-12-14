// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"database/sql"
	"encoding/binary"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ellanetworks/core/internal/dbwriter"
)

func fastWALCheckpoints(t *testing.T) {
	t.Helper()

	previous := walCheckpointInterval
	walCheckpointInterval = 20 * time.Millisecond

	t.Cleanup(func() { walCheckpointInterval = previous })
}

func walFileFrames(t *testing.T, database *Database) int {
	t.Helper()

	var busy, frames, checkpointed int
	if err := database.writer().QueryRowContext(t.Context(), "PRAGMA wal_checkpoint(PASSIVE)").Scan(&busy, &frames, &checkpointed); err != nil {
		t.Fatalf("wal_checkpoint: %v", err)
	}

	return frames
}

func insertTestRadioEvents(t *testing.T, database *Database, n int) {
	t.Helper()

	events := make([]*dbwriter.RadioEvent, n)
	for i := range events {
		events[i] = &dbwriter.RadioEvent{
			Timestamp: time.Now().UnixMilli(), Protocol: "NGAP", MessageType: "InitialUEMessage", Direction: "inbound",
			LocalAddress: "10.0.0.1:38412", RemoteAddress: "10.0.1.1:38412", RadioName: "gnb", RadioRef: "ref", Raw: make([]byte, 200),
			Details: "{}",
		}
	}

	if err := database.InsertRadioEvents(t.Context(), events); err != nil {
		t.Errorf("InsertRadioEvents: %v", err)
	}
}

func TestTruncateWALAfterReaders(t *testing.T) {
	ctx := t.Context()
	database := newChunkTestDB(t)

	insertTestRadioEvents(t, database, 50)

	tx, err := database.reader().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}

	var n int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+RadioEventsTableName).Scan(&n); err != nil {
		t.Fatalf("read: %v", err)
	}

	insertTestRadioEvents(t, database, 50)

	if frames := walFileFrames(t, database); frames == 0 {
		t.Fatal("no WAL frames before the checkpoint")
	}

	go func() {
		time.Sleep(walCheckpointWait / 4)

		_ = tx.Rollback()
	}()

	if err := database.truncateWAL(ctx); err != nil {
		t.Fatalf("truncateWAL: %v", err)
	}

	if info, err := os.Stat(database.Path() + "-wal"); err != nil || info.Size() != 0 {
		t.Fatalf("WAL after truncate = %+v, %v, want empty", info, err)
	}

	var wait int
	if err := database.writer().QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&wait); err != nil || wait != 5000 {
		t.Fatalf("busy_timeout after truncate = %d, %v", wait, err)
	}
}

func walCheckpointSequence(path string) (uint32, bool) {
	f, err := os.Open(path + "-wal")
	if err != nil {
		return 0, false
	}

	defer func() { _ = f.Close() }()

	var header [16]byte
	if _, err := f.ReadAt(header[:], 0); err != nil {
		return 0, false
	}

	return binary.BigEndian.Uint32(header[12:]), true
}

func TestWALTruncatesUnderEventListing(t *testing.T) {
	fastWALCheckpoints(t)

	database := newChunkTestDB(t)

	if _, err := database.PlainDB().ExecContext(t.Context(), `WITH RECURSIVE g(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM g WHERE x < 300000)
		INSERT INTO `+RadioEventsTableName+` (timestamp, protocol, message_type, direction, local_address, remote_address, radio_name, radio_ref, raw, details)
		SELECT x, 'NGAP', 'InitialUEMessage', 'inbound', '10.0.0.1:38412', '10.0.1.1:38412', 'gnb', 'ref-' || (x % 50), zeroblob(200), '{}' FROM g`); err != nil {
		t.Fatalf("preload: %v", err)
	}

	if _, err := database.PlainDB().ExecContext(t.Context(), "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatalf("wal_checkpoint: %v", err)
	}

	var (
		wg        sync.WaitGroup
		truncated atomic.Bool
		peak      atomic.Int64
		done      atomic.Bool
	)

	deadline := time.Now().Add(2 * time.Minute)
	running := func() bool { return !done.Load() && time.Now().Before(deadline) }

	for range 4 {
		wg.Go(func() {
			for running() {
				insertTestRadioEvents(t, database, 50)
			}
		})
	}

	for range 2 {
		wg.Go(func() {
			for running() {
				if _, _, err := database.ListRadioEvents(t.Context(), 1, 25, nil); err != nil {
					t.Errorf("ListRadioEvents: %v", err)
				}
			}
		})
	}

	wg.Go(func() {
		defer done.Store(true)

		last, seen := walCheckpointSequence(database.Path())

		for running() {
			if seq, ok := walCheckpointSequence(database.Path()); ok {
				if seen && seq != last {
					truncated.Store(true)
					return
				}

				last, seen = seq, true
			}

			if info, err := os.Stat(database.Path() + "-wal"); err == nil && info.Size() > peak.Load() {
				peak.Store(info.Size())
			}

			if peak.Load() > 4*walSizeLimit {
				return
			}

			time.Sleep(time.Millisecond)
		}
	})

	wg.Wait()

	t.Logf("WAL truncated %v, peak %d bytes", truncated.Load(), peak.Load())

	if !truncated.Load() {
		t.Fatal("the WAL was never truncated under event listing")
	}
}
