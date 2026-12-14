// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ellanetworks/core/internal/dbwriter"
	"github.com/ellanetworks/core/internal/logger"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

const FlowReportsTableName = "flow_reports"

const (
	insertFlowReportOfKnownIMSISQL = "INSERT INTO " + FlowReportsTableName + " (subscriber_id, source_ip, destination_ip, source_port, destination_port, protocol, packets, bytes, start_time, end_time, direction, action) SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM " + SubscribersTableName + " WHERE imsi = ?) OR EXISTS (SELECT 1 FROM " + VisitorsTableName + " WHERE imsi = ?)"
	deleteOldFlowReportsSQL        = "DELETE FROM " + FlowReportsTableName + " WHERE end_time < ?"
	deleteAllFlowReportsSQL        = "DELETE FROM " + FlowReportsTableName
)

const listFlowReportsPagedFilteredSQL = `
  SELECT id, subscriber_id, source_ip, destination_ip, source_port, destination_port, protocol, packets, bytes, start_time, end_time, direction, action
  FROM ` + FlowReportsTableName + `
  WHERE
    (?1 IS NULL OR subscriber_id = ?1)
    AND (?2 IS NULL OR protocol = ?2)
    AND (?3 IS NULL OR source_ip = ?3)
    AND (?4 IS NULL OR destination_ip = ?4)
    AND (?5 IS NULL OR source_port = ?5)
    AND (?6 IS NULL OR destination_port = ?6)
    AND (?7 IS NULL OR end_time >= ?7)
    AND (?8 IS NULL OR start_time < ?8)
    AND (?9 IS NULL OR direction = ?9)
    AND (?10 IS NULL OR action = ?10)
    AND id > ?11 AND id <= ?12
  ORDER BY id DESC
  LIMIT ?13
  OFFSET ?14
`

const countFlowReportsFilteredSQL = `
  SELECT COUNT(*)
  FROM ` + FlowReportsTableName + `
  WHERE
    (?1 IS NULL OR subscriber_id = ?1)
    AND (?2 IS NULL OR protocol = ?2)
    AND (?3 IS NULL OR source_ip = ?3)
    AND (?4 IS NULL OR destination_ip = ?4)
    AND (?5 IS NULL OR source_port = ?5)
    AND (?6 IS NULL OR destination_port = ?6)
    AND (?7 IS NULL OR end_time >= ?7)
    AND (?8 IS NULL OR start_time < ?8)
    AND (?9 IS NULL OR direction = ?9)
    AND (?10 IS NULL OR action = ?10)
    AND id > ?11 AND id <= ?12
`

const listFlowReportsFilteredByDaySQL = `
SELECT id, subscriber_id, source_ip, destination_ip, source_port, destination_port, protocol, packets, bytes, start_time, end_time, direction, action
FROM ` + FlowReportsTableName + `
WHERE
    (?1 IS NULL OR subscriber_id = ?1)
    AND (?2 IS NULL OR protocol = ?2)
    AND (?3 IS NULL OR source_ip = ?3)
    AND (?4 IS NULL OR destination_ip = ?4)
    AND (?5 IS NULL OR source_port = ?5)
    AND (?6 IS NULL OR destination_port = ?6)
    AND (?7 IS NULL OR end_time >= ?7)
    AND (?8 IS NULL OR start_time < ?8)
    AND (?9 IS NULL OR direction = ?9)
    AND (?10 IS NULL OR action = ?10)
ORDER BY end_time ASC
`

const listFlowReportsFilteredBySubscriberSQL = `
SELECT id, subscriber_id, source_ip, destination_ip, source_port, destination_port, protocol, packets, bytes, start_time, end_time, direction, action
FROM ` + FlowReportsTableName + `
WHERE
    (?1 IS NULL OR subscriber_id = ?1)
    AND (?2 IS NULL OR protocol = ?2)
    AND (?3 IS NULL OR source_ip = ?3)
    AND (?4 IS NULL OR destination_ip = ?4)
    AND (?5 IS NULL OR source_port = ?5)
    AND (?6 IS NULL OR destination_port = ?6)
    AND (?7 IS NULL OR end_time >= ?7)
    AND (?8 IS NULL OR start_time < ?8)
    AND (?9 IS NULL OR direction = ?9)
    AND (?10 IS NULL OR action = ?10)
ORDER BY subscriber_id ASC, end_time ASC
`

const flowReportProtocolCountsSQL = `
SELECT protocol, COUNT(*)
FROM ` + FlowReportsTableName + `
WHERE
    (?1 IS NULL OR subscriber_id = ?1)
    AND (?2 IS NULL OR protocol = ?2)
    AND (?3 IS NULL OR source_ip = ?3)
    AND (?4 IS NULL OR destination_ip = ?4)
    AND (?5 IS NULL OR source_port = ?5)
    AND (?6 IS NULL OR destination_port = ?6)
    AND (?7 IS NULL OR end_time >= ?7)
    AND (?8 IS NULL OR start_time < ?8)
    AND (?9 IS NULL OR direction = ?9)
    AND (?10 IS NULL OR action = ?10)
    AND id > ?11 AND id <= ?12
GROUP BY protocol
`

const flowReportTopDestinationsUplinkSQL = `
SELECT destination_ip, COUNT(*)
FROM ` + FlowReportsTableName + `
WHERE
    (?1 IS NULL OR subscriber_id = ?1)
    AND (?2 IS NULL OR protocol = ?2)
    AND (?3 IS NULL OR source_ip = ?3)
    AND (?4 IS NULL OR destination_ip = ?4)
    AND (?5 IS NULL OR source_port = ?5)
    AND (?6 IS NULL OR destination_port = ?6)
    AND (?7 IS NULL OR end_time >= ?7)
    AND (?8 IS NULL OR start_time < ?8)
    AND direction = 'uplink'
    AND (?10 IS NULL OR action = ?10)
    AND id > ?11 AND id <= ?12
GROUP BY destination_ip
`

const flowReportTopDestinations = 10

type FlowReportProtocolCount struct {
	Protocol uint8
	Count    int
}

type FlowReportIPCount struct {
	IP    string
	Count int
}

type FlowReportFilters struct {
	SubscriberID    *string // exact match (IMSI)
	Protocol        *uint8  // exact match
	SourceIP        *string // exact match
	DestinationIP   *string // exact match
	SourcePort      *uint16 // exact match
	DestinationPort *uint16 // exact match
	RangeStart      *int64  // epoch milliseconds, inclusive
	RangeEnd        *int64  // epoch milliseconds, exclusive
	Direction       *string // "uplink" or "downlink"
	Action          *uint8  // 0 = "allow", 1 = "drop"
}

// InsertFlowReports inserts multiple flow reports in a single SQLite
// transaction. This is significantly faster than individual inserts because
// SQLite only performs one fsync per transaction instead of one per row.
func (db *Database) InsertFlowReports(ctx context.Context, flowReports []*dbwriter.FlowReport) (err error) {
	if len(flowReports) == 0 {
		return nil
	}

	operation := "INSERT"

	var batchAttrs []attribute.KeyValue

	if len(flowReports) > 1 {
		operation = "BATCH INSERT"
		batchAttrs = []attribute.KeyValue{semconv.DBOperationBatchSize(len(flowReports))}
	}

	querySummary := fmt.Sprintf("%s %s", operation, FlowReportsTableName)

	ctx, finish := startDBQueryNamed(ctx, querySummary, FlowReportsTableName, operation, batchAttrs...)
	defer func() { finish(err) }()

	tx, err := db.writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction failed: %w", err)
	}

	orphaned := 0

	for _, fr := range flowReports {
		inserted, err := insertFlowReportOfKnownIMSI(ctx, tx, fr)
		if err != nil {
			_ = tx.Rollback()

			return fmt.Errorf("insert failed: %w", err)
		}

		if !inserted {
			orphaned++
		}
	}

	if orphaned > 0 {
		trace.SpanFromContext(ctx).SetAttributes(attribute.Int("ella.db.batch_orphaned", orphaned))
		logger.DBLog.Warn("Dropped flow reports for deleted subscribers",
			zap.Int("dropped", orphaned),
			zap.Int("batch_size", len(flowReports)),
		)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit failed: %w", err)
	}

	return nil
}

func (db *Database) ListFlowReports(ctx context.Context, page int, perPage int, filters *FlowReportFilters) (_ []dbwriter.FlowReport, _ int, err error) {
	ctx, finish := startDBQueryNamed(ctx, "SELECT "+FlowReportsTableName+" (paged+filtered)", FlowReportsTableName, "SELECT", attribute.Int("ella.db.page", page), attribute.Int("ella.db.page_size", perPage))
	defer func() { finish(err) }()

	if filters == nil {
		filters = &FlowReportFilters{}
	}

	reports, count, err := queryNewestPage(ctx, db.reader(), FlowReportsTableName, countFlowReportsFilteredSQL, listFlowReportsPagedFilteredSQL, scanFlowReport, perPage, (page-1)*perPage, filters.SubscriberID, filters.Protocol, filters.SourceIP, filters.DestinationIP, filters.SourcePort, filters.DestinationPort, filters.RangeStart, filters.RangeEnd, filters.Direction, filters.Action)
	if err != nil {
		return nil, 0, fmt.Errorf("query failed: %w", err)
	}

	return reports, count, nil
}

// DeleteOldFlowReports removes flow reports older than the specified retention period in days.
func (db *Database) DeleteOldFlowReports(ctx context.Context, days int) (err error) {
	ctx, finish := startDBQueryNamed(ctx, "DELETE "+FlowReportsTableName+" (retention)", FlowReportsTableName, "DELETE", attribute.Int("retention.days", days))
	defer func() { finish(err) }()

	cutoff := dbwriter.EpochMillis(time.Now().UTC().AddDate(0, 0, -days))

	_, err = db.writer().ExecContext(ctx, deleteOldFlowReportsSQL, cutoff)
	if err != nil {
		return fmt.Errorf("query failed: %w", err)
	}

	return nil
}

func (db *Database) ClearFlowReports(ctx context.Context) (err error) {
	ctx, finish := startDBQueryNamed(ctx, "DELETE "+FlowReportsTableName+" (all)", FlowReportsTableName, "DELETE")
	defer func() { finish(err) }()

	_, err = db.writer().ExecContext(ctx, deleteAllFlowReportsSQL)
	if err != nil {
		return fmt.Errorf("query failed: %w", err)
	}

	return nil
}

func (db *Database) ListFlowReportsByDay(ctx context.Context, filters *FlowReportFilters) (_ []dbwriter.FlowReport, err error) {
	ctx, finish := startDBQueryNamed(ctx, "SELECT "+FlowReportsTableName+" (by day)", FlowReportsTableName, "SELECT")
	defer func() { finish(err) }()

	if filters == nil {
		filters = &FlowReportFilters{}
	}

	results, err := queryAll(ctx, db.reader(), listFlowReportsFilteredByDaySQL, scanFlowReport, filters.SubscriberID, filters.Protocol, filters.SourceIP, filters.DestinationIP, filters.SourcePort, filters.DestinationPort, filters.RangeStart, filters.RangeEnd, filters.Direction, filters.Action)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return results, nil
}

func (db *Database) ListFlowReportsBySubscriber(ctx context.Context, filters *FlowReportFilters) (_ []dbwriter.FlowReport, err error) {
	ctx, finish := startDBQueryNamed(ctx, "SELECT "+FlowReportsTableName+" (by subscriber)", FlowReportsTableName, "SELECT")
	defer func() { finish(err) }()

	if filters == nil {
		filters = &FlowReportFilters{}
	}

	results, err := queryAll(ctx, db.reader(), listFlowReportsFilteredBySubscriberSQL, scanFlowReport, filters.SubscriberID, filters.Protocol, filters.SourceIP, filters.DestinationIP, filters.SourcePort, filters.DestinationPort, filters.RangeStart, filters.RangeEnd, filters.Direction, filters.Action)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return results, nil
}

// GetFlowReportStats returns aggregated protocol counts and top destination IPs for uplink traffic.
func (db *Database) GetFlowReportStats(ctx context.Context, filters *FlowReportFilters) (_ []FlowReportProtocolCount, _ []FlowReportIPCount, err error) {
	ctx, finish := startDBQueryNamed(ctx, "SELECT "+FlowReportsTableName+" (stats)", FlowReportsTableName, "SELECT")
	defer func() { finish(err) }()

	if filters == nil {
		filters = &FlowReportFilters{}
	}

	args := []any{filters.SubscriberID, filters.Protocol, filters.SourceIP, filters.DestinationIP, filters.SourcePort, filters.DestinationPort, filters.RangeStart, filters.RangeEnd, filters.Direction, filters.Action}
	protocolCounts := map[uint8]int{}
	destinationCounts := map[string]int{}

	err = newestIDChunks(ctx, db.reader(), FlowReportsTableName, func(low, high int64) error {
		bounded := append(slices.Clip(args), low, high)

		protocols, err := queryAll(ctx, db.reader(), flowReportProtocolCountsSQL, scanFlowReportProtocolCount, bounded...)
		if err != nil {
			return fmt.Errorf("protocol counts query failed: %w", err)
		}

		for _, p := range protocols {
			protocolCounts[p.Protocol] += p.Count
		}

		destinations, err := queryAll(ctx, db.reader(), flowReportTopDestinationsUplinkSQL, scanFlowReportIPCount, bounded...)
		if err != nil {
			return fmt.Errorf("top destinations uplink query failed: %w", err)
		}

		for _, d := range destinations {
			destinationCounts[d.IP] += d.Count
		}

		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	var protocols []FlowReportProtocolCount

	for protocol, count := range protocolCounts {
		protocols = append(protocols, FlowReportProtocolCount{Protocol: protocol, Count: count})
	}

	slices.SortFunc(protocols, func(a, b FlowReportProtocolCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Protocol, b.Protocol))
	})

	var destinationsUplink []FlowReportIPCount

	for ip, count := range destinationCounts {
		destinationsUplink = append(destinationsUplink, FlowReportIPCount{IP: ip, Count: count})
	}

	slices.SortFunc(destinationsUplink, func(a, b FlowReportIPCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), strings.Compare(a.IP, b.IP))
	})

	if len(destinationsUplink) > flowReportTopDestinations {
		destinationsUplink = destinationsUplink[:flowReportTopDestinations]
	}

	return protocols, destinationsUplink, nil
}

func insertFlowReportOfKnownIMSI(ctx context.Context, tx *sql.Tx, fr *dbwriter.FlowReport) (bool, error) {
	res, err := tx.ExecContext(ctx, insertFlowReportOfKnownIMSISQL, fr.SubscriberID, fr.SourceIP, fr.DestinationIP, fr.SourcePort, fr.DestinationPort, fr.Protocol, fr.Packets, fr.Bytes, fr.StartTime, fr.EndTime, fr.Direction, fr.Action, fr.SubscriberID, fr.SubscriberID)
	if err != nil {
		return false, err
	}

	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}

	return n > 0, nil
}

func scanFlowReport(row scanner) (dbwriter.FlowReport, error) {
	var v dbwriter.FlowReport

	if err := row.Scan(&v.ID, &v.SubscriberID, &v.SourceIP, &v.DestinationIP, &v.SourcePort, &v.DestinationPort, &v.Protocol, &v.Packets, &v.Bytes, &v.StartTime, &v.EndTime, &v.Direction, &v.Action); err != nil {
		return dbwriter.FlowReport{}, err
	}

	return v, nil
}

func scanFlowReportProtocolCount(row scanner) (FlowReportProtocolCount, error) {
	var v FlowReportProtocolCount

	if err := row.Scan(&v.Protocol, &v.Count); err != nil {
		return FlowReportProtocolCount{}, err
	}

	return v, nil
}

func scanFlowReportIPCount(row scanner) (FlowReportIPCount, error) {
	var v FlowReportIPCount

	if err := row.Scan(&v.IP, &v.Count); err != nil {
		return FlowReportIPCount{}, err
	}

	return v, nil
}
