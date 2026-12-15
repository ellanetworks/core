// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"fmt"
	"time"
)

const (
	walCheckpointFrames = 10000
	walCheckpointWait   = 100 * time.Millisecond
	walSizeLimit        = 32 << 20
)

var walCheckpointInterval = time.Second

type walCheckpointer struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (db *Database) startWALCheckpointer() {
	ctx, cancel := context.WithCancel(context.Background())
	db.checkpointer = &walCheckpointer{cancel: cancel, done: make(chan struct{})}

	go db.runWALCheckpointer(ctx, db.checkpointer.done)
}

func (db *Database) stopWALCheckpointer() {
	if db.checkpointer == nil {
		return
	}

	db.checkpointer.cancel()
	<-db.checkpointer.done
}

func (db *Database) runWALCheckpointer(ctx context.Context, done chan struct{}) {
	defer close(done)

	ticker := time.NewTicker(walCheckpointInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		_ = db.checkpointWAL(ctx)
	}
}

func (db *Database) checkpointWAL(ctx context.Context) error {
	var busy, frames, checkpointed int

	if err := db.writer().QueryRowContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)").Scan(&busy, &frames, &checkpointed); err != nil {
		return err
	}

	if frames < walCheckpointFrames {
		return nil
	}

	return db.truncateWAL(ctx)
}

func (db *Database) truncateWAL(ctx context.Context) error {
	conn, err := db.writer().Conn(ctx)
	if err != nil {
		return err
	}

	defer func() { _ = conn.Close() }()

	var wait int
	if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&wait); err != nil {
		return err
	}

	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", walCheckpointWait.Milliseconds())); err != nil {
		return err
	}

	var busy, frames, checkpointed int

	err = conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &checkpointed)

	if _, resetErr := conn.ExecContext(context.WithoutCancel(ctx), fmt.Sprintf("PRAGMA busy_timeout = %d", wait)); resetErr != nil {
		return resetErr
	}

	return err
}
