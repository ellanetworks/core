// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/dbwriter"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
)

const RadioEventsTableName = "network_logs"

const (
	deleteOldRadioEventsSQL = "DELETE FROM " + RadioEventsTableName + " WHERE timestamp < ?"
	deleteAllRadioEventsSQL = "DELETE FROM " + RadioEventsTableName
)

const (
	radioEventColumns = "id, timestamp, protocol, message_type, direction, local_address, remote_address, radio_name, radio_ref, imsi, ran_ue_id, raw, details"

	radioEventFilterClause = `
  WHERE
    (?1      IS NULL OR protocol      = ?1)
    AND (?2 IS NULL OR direction = ?2)
    AND (?3 IS NULL OR radio_ref = ?3)
    AND (?4 IS NULL OR message_type     = ?4)
    AND (?5  IS NULL OR timestamp >= ?5)
    AND (?6    IS NULL OR timestamp <  ?6)
    AND (?7 IS NULL OR imsi = ?7)
`

	insertRadioEventSQL  = "INSERT INTO " + RadioEventsTableName + " (timestamp, protocol, message_type, direction, local_address, remote_address, radio_name, radio_ref, imsi, ran_ue_id, raw, details) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
	getRadioEventByIDSQL = "SELECT " + radioEventColumns + " FROM " + RadioEventsTableName + " WHERE id = ?"
	listRadioEventsSQL   = `
  SELECT ` + radioEventColumns + `
  FROM ` + RadioEventsTableName + radioEventFilterClause + `
    AND id > ?8 AND id <= ?9
  ORDER BY id DESC
  LIMIT ?10
  OFFSET ?11
`
	countRadioEventsSQL = "\n  SELECT COUNT(*)\n  FROM " + RadioEventsTableName + radioEventFilterClause + "    AND id > ?8 AND id <= ?9\n"

	attributeRadioEventsSQL = "UPDATE " + RadioEventsTableName + " INDEXED BY idx_network_logs_timestamp SET imsi = ? WHERE radio_ref = ? AND ran_ue_id = ? AND timestamp >= ? AND imsi IS NULL"
)

func insertRadioEventArgs(e *dbwriter.RadioEvent) []any {
	var imsi sql.NullString
	if e.IMSI != "" {
		imsi = sql.NullString{String: e.IMSI, Valid: true}
	}

	var ranUeID sql.NullInt64
	if e.RanUeID != nil {
		ranUeID = sql.NullInt64{Int64: *e.RanUeID, Valid: true}
	}

	return []any{e.Timestamp, e.Protocol, e.MessageType, e.Direction, e.LocalAddress, e.RemoteAddress, e.RadioName, e.RadioRef, imsi, ranUeID, e.Raw, e.Details}
}

type RadioEventFilters struct {
	Protocol      *string // exact match
	Direction     *string // "inbound" | "outbound"
	RadioRef      *string // exact match
	MessageType   *string // exact match
	TimestampFrom *int64  // epoch milliseconds, inclusive lower bound
	TimestampTo   *int64  // epoch milliseconds, exclusive upper bound
	IMSI          *string
}

func (db *Database) InsertRadioEvent(ctx context.Context, radioEvent *dbwriter.RadioEvent) (err error) {
	ctx, finish := startDBQuery(ctx, RadioEventsTableName, "INSERT")
	defer func() { finish(err) }()

	_, err = db.writer().ExecContext(ctx, insertRadioEventSQL, insertRadioEventArgs(radioEvent)...)
	if err != nil {
		return fmt.Errorf("query failed: %w", err)
	}

	return nil
}

func (db *Database) InsertRadioEvents(ctx context.Context, radioEvents []*dbwriter.RadioEvent) (err error) {
	switch len(radioEvents) {
	case 0:
		return nil
	case 1:
		return db.InsertRadioEvent(ctx, radioEvents[0])
	}

	ctx, finish := startDBQuery(ctx, RadioEventsTableName, "BATCH INSERT", semconv.DBOperationBatchSize(len(radioEvents)))
	defer func() { finish(err) }()

	tx, err := db.writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction failed: %w", err)
	}

	for _, radioEvent := range radioEvents {
		if _, err := tx.ExecContext(ctx, insertRadioEventSQL, insertRadioEventArgs(radioEvent)...); err != nil {
			_ = tx.Rollback()

			return fmt.Errorf("query failed: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit failed: %w", err)
	}

	return nil
}

func (db *Database) ListRadioEvents(ctx context.Context, page int, perPage int, filters *RadioEventFilters) (_ []dbwriter.RadioEvent, _ int, err error) {
	ctx, finish := startDBQueryNamed(ctx, "SELECT "+RadioEventsTableName+" (paged+filtered)", RadioEventsTableName, "SELECT", attribute.Int("ella.db.page", page), attribute.Int("ella.db.page_size", perPage))
	defer func() { finish(err) }()

	if filters == nil {
		filters = &RadioEventFilters{}
	}

	logs, count, err := queryNewestPage(ctx, db.reader(), RadioEventsTableName, countRadioEventsSQL, listRadioEventsSQL, scanRadioEvent, perPage, (page-1)*perPage, filters.Protocol, filters.Direction, filters.RadioRef, filters.MessageType, filters.TimestampFrom, filters.TimestampTo, filters.IMSI)
	if err != nil {
		return nil, 0, fmt.Errorf("query failed: %w", err)
	}

	return logs, count, nil
}

func (db *Database) AttributeRadioEvents(ctx context.Context, a *dbwriter.RadioEventAttribution) (err error) {
	ctx, finish := startDBQueryNamed(ctx, "UPDATE "+RadioEventsTableName+" (attribute)", RadioEventsTableName, "UPDATE")
	defer func() { finish(err) }()

	_, err = db.writer().ExecContext(ctx, attributeRadioEventsSQL, a.IMSI, a.RadioRef, a.RanUeID, a.Since)
	if err != nil {
		return fmt.Errorf("query failed: %w", err)
	}

	return nil
}

// DeleteOldRadioEvents removes logs older than the specified retention period in days.
func (db *Database) DeleteOldRadioEvents(ctx context.Context, days int) (err error) {
	ctx, finish := startDBQueryNamed(ctx, "DELETE "+RadioEventsTableName+" (retention)", RadioEventsTableName, "DELETE", attribute.Int("retention.days", days))
	defer func() { finish(err) }()

	cutoff := dbwriter.EpochMillis(time.Now().UTC().AddDate(0, 0, -days))

	_, err = db.writer().ExecContext(ctx, deleteOldRadioEventsSQL, cutoff)
	if err != nil {
		return fmt.Errorf("query failed: %w", err)
	}

	return nil
}

func (db *Database) ClearRadioEvents(ctx context.Context) (err error) {
	ctx, finish := startDBQueryNamed(ctx, "DELETE "+RadioEventsTableName+" (all)", RadioEventsTableName, "DELETE")
	defer func() { finish(err) }()

	_, err = db.writer().ExecContext(ctx, deleteAllRadioEventsSQL)
	if err != nil {
		return fmt.Errorf("query failed: %w", err)
	}

	return nil
}

func (db *Database) GetRadioEventByID(ctx context.Context, id int) (_ *dbwriter.RadioEvent, err error) {
	ctx, finish := startDBQueryNamed(ctx, "SELECT "+RadioEventsTableName+" (by ID)", RadioEventsTableName, "SELECT", attribute.Int("radio_event.id", id))
	defer func() { finish(err) }()

	log, err := scanRadioEvent(db.reader().QueryRowContext(ctx, getRadioEventByIDSQL, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, fmt.Errorf("query failed: %w", err)
	}

	return &log, nil
}

func scanRadioEvent(row scanner) (dbwriter.RadioEvent, error) {
	var (
		v       dbwriter.RadioEvent
		imsi    sql.NullString
		ranUeID sql.NullInt64
	)

	if err := row.Scan(&v.ID, &v.Timestamp, &v.Protocol, &v.MessageType, &v.Direction, &v.LocalAddress, &v.RemoteAddress, &v.RadioName, &v.RadioRef, &imsi, &ranUeID, &v.Raw, &v.Details); err != nil {
		return dbwriter.RadioEvent{}, err
	}

	v.IMSI = imsi.String

	if ranUeID.Valid {
		v.RanUeID = &ranUeID.Int64
	}

	return v, nil
}
