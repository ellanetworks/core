// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ellanetworks/core/internal/dbwriter"
)

const (
	oneRadioEventPageSQL = `
  SELECT ` + radioEventColumns + `, COUNT(*) OVER()
  FROM ` + RadioEventsTableName + `
  WHERE
    (?1 IS NULL OR protocol = ?1)
    AND (?2 IS NULL OR direction = ?2)
    AND (?3 IS NULL OR radio_ref = ?3)
    AND (?4 IS NULL OR message_type = ?4)
    AND (?5 IS NULL OR timestamp >= ?5)
    AND (?6 IS NULL OR timestamp < ?6)
  ORDER BY id DESC
  LIMIT ?7
  OFFSET ?8`

	flowReportOneFilter = `
  WHERE
    (?1 IS NULL OR subscriber_id = ?1)
    AND (?2 IS NULL OR protocol = ?2)
    AND (?3 IS NULL OR source_ip = ?3)
    AND (?4 IS NULL OR destination_ip = ?4)
    AND (?5 IS NULL OR source_port = ?5)
    AND (?6 IS NULL OR destination_port = ?6)
    AND (?7 IS NULL OR end_time >= ?7)
    AND (?8 IS NULL OR start_time < ?8)
    AND (?10 IS NULL OR action = ?10)`

	oneFlowReportPageSQL = `
  SELECT id, subscriber_id, source_ip, destination_ip, source_port, destination_port, protocol, packets, bytes, start_time, end_time, direction, action, COUNT(*) OVER()
  FROM ` + FlowReportsTableName + flowReportOneFilter + `
    AND (?9 IS NULL OR direction = ?9)
  ORDER BY id DESC
  LIMIT ?11
  OFFSET ?12`

	oneFlowReportProtocolsSQL = `SELECT protocol, COUNT(*) FROM ` + FlowReportsTableName + flowReportOneFilter + `
    AND (?9 IS NULL OR direction = ?9)
  GROUP BY protocol ORDER BY COUNT(*) DESC, protocol`

	oneFlowReportDestinationsSQL = `SELECT destination_ip, COUNT(*) FROM ` + FlowReportsTableName + flowReportOneFilter + `
    AND direction = 'uplink'
  GROUP BY destination_ip ORDER BY COUNT(*) DESC, destination_ip LIMIT 10`
)

func withIDChunkRows(t *testing.T, n int64) {
	t.Helper()

	previous := idChunkRows
	idChunkRows = n

	t.Cleanup(func() { idChunkRows = previous })
}

func newChunkTestDB(t *testing.T) *Database {
	t.Helper()

	database, err := NewDatabaseWithoutRaft(t.Context(), filepath.Join(t.TempDir(), "ella.db"))
	if err != nil {
		t.Fatalf("NewDatabaseWithoutRaft: %v", err)
	}

	t.Cleanup(func() { _ = database.Close() })

	return database
}

func ptr[T any](v T) *T {
	return &v
}

func TestRadioEventScansMatchOneQuery(t *testing.T) {
	database := newChunkTestDB(t)

	var events []*dbwriter.RadioEvent

	for i := range 60 {
		events = append(events, &dbwriter.RadioEvent{
			Timestamp: int64(1000 + i*10), Protocol: []string{"NGAP", "S1AP"}[i%2], MessageType: []string{"A", "B", "C"}[i%3],
			Direction: []string{"inbound", "outbound"}[i%2], LocalAddress: "10.0.0.1", RemoteAddress: "10.0.0.2",
			RadioName: "gnb", RadioRef: fmt.Sprintf("ref-%d", i%4), Raw: []byte{byte(i)}, Details: "{}",
		})
	}

	if err := database.InsertRadioEvents(t.Context(), events); err != nil {
		t.Fatalf("InsertRadioEvents: %v", err)
	}

	if _, err := database.PlainDB().ExecContext(t.Context(), "DELETE FROM "+RadioEventsTableName+" WHERE id % 7 = 0"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	for _, filters := range []RadioEventFilters{
		{},
		{Protocol: ptr("NGAP")},
		{RadioRef: ptr("ref-1"), MessageType: ptr("B")},
		{TimestampFrom: ptr(int64(1200)), TimestampTo: ptr(int64(1450))},
		{Direction: ptr("nowhere")},
	} {
		for _, page := range []struct{ page, perPage int }{{1, 25}, {2, 7}, {3, 4}, {9, 10}} {
			want, wantTotal, err := queryPageWithTotal(t.Context(), database.reader(), oneRadioEventPageSQL, scanRadioEvent, filters.Protocol, filters.Direction, filters.RadioRef, filters.MessageType, filters.TimestampFrom, filters.TimestampTo, page.perPage, (page.page-1)*page.perPage)
			if err != nil {
				t.Fatalf("one query: %v", err)
			}

			if len(want) == 0 {
				if wantTotal, err = queryCount(t.Context(), database.reader(), "SELECT COUNT(*) FROM ("+oneRadioEventPageSQL+")", filters.Protocol, filters.Direction, filters.RadioRef, filters.MessageType, filters.TimestampFrom, filters.TimestampTo, -1, 0); err != nil {
					t.Fatalf("one count: %v", err)
				}
			}

			for _, rows := range []int64{1, 2, 3, 7, 20000} {
				t.Run(fmt.Sprintf("%+v/%d/%d/%d", filters, page.page, page.perPage, rows), func(t *testing.T) {
					withIDChunkRows(t, rows)

					got, total, err := database.ListRadioEvents(t.Context(), page.page, page.perPage, &filters)
					if err != nil {
						t.Fatalf("ListRadioEvents: %v", err)
					}

					if !reflect.DeepEqual(got, want) || total != wantTotal {
						t.Fatalf("ListRadioEvents = %+v, %d, want %+v, %d", got, total, want, wantTotal)
					}
				})
			}
		}
	}
}

func TestFlowReportScansMatchOneQuery(t *testing.T) {
	database := newChunkTestDB(t)

	if _, err := database.PlainDB().ExecContext(t.Context(), `WITH RECURSIVE g(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM g WHERE x < 80)
		INSERT INTO `+FlowReportsTableName+` (subscriber_id, source_ip, destination_ip, source_port, destination_port, protocol, packets, bytes, start_time, end_time, direction, action)
		SELECT '00101000000000' || (x % 3), '10.0.0.' || (x % 5), '8.8.8.' || (x * 7 % 23), 1000 + x, 443, CASE WHEN x % 4 = 0 THEN 17 WHEN x % 4 = 1 THEN 1 ELSE 6 END,
			x, x * 10, x * 100, x * 100 + 50, CASE WHEN x % 3 = 0 THEN 'downlink' ELSE 'uplink' END, x % 5 = 0 FROM g`); err != nil {
		t.Fatalf("insert: %v", err)
	}

	if _, err := database.PlainDB().ExecContext(t.Context(), "DELETE FROM "+FlowReportsTableName+" WHERE id % 9 = 0"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	for _, filters := range []FlowReportFilters{
		{},
		{SubscriberID: ptr("001010000000001")},
		{Protocol: ptr(uint8(6)), Direction: ptr("uplink")},
		{RangeStart: ptr(int64(2000)), RangeEnd: ptr(int64(6000))},
		{DestinationIP: ptr("8.8.8.4"), Action: ptr(uint8(0))},
		{SourcePort: ptr(uint16(1)), DestinationPort: ptr(uint16(443))},
	} {
		args := []any{filters.SubscriberID, filters.Protocol, filters.SourceIP, filters.DestinationIP, filters.SourcePort, filters.DestinationPort, filters.RangeStart, filters.RangeEnd, filters.Direction, filters.Action}

		wantProtocols, err := queryAll(t.Context(), database.reader(), oneFlowReportProtocolsSQL, scanFlowReportProtocolCount, args...)
		if err != nil {
			t.Fatalf("one protocols query: %v", err)
		}

		wantDestinations, err := queryAll(t.Context(), database.reader(), oneFlowReportDestinationsSQL, scanFlowReportIPCount, args...)
		if err != nil {
			t.Fatalf("one destinations query: %v", err)
		}

		for _, page := range []struct{ page, perPage int }{{1, 25}, {2, 7}, {3, 4}, {20, 10}} {
			want, wantTotal, err := queryPageWithTotal(t.Context(), database.reader(), oneFlowReportPageSQL, scanFlowReport, append(args, page.perPage, (page.page-1)*page.perPage)...)
			if err != nil {
				t.Fatalf("one query: %v", err)
			}

			if len(want) == 0 {
				if wantTotal, err = queryCount(t.Context(), database.reader(), "SELECT COUNT(*) FROM ("+oneFlowReportPageSQL+")", append(args, -1, 0)...); err != nil {
					t.Fatalf("one count: %v", err)
				}
			}

			for _, rows := range []int64{1, 2, 3, 7, 20000} {
				t.Run(fmt.Sprintf("%d/%d/%d", page.page, page.perPage, rows), func(t *testing.T) {
					withIDChunkRows(t, rows)

					got, total, err := database.ListFlowReports(t.Context(), page.page, page.perPage, &filters)
					if err != nil {
						t.Fatalf("ListFlowReports: %v", err)
					}

					if !reflect.DeepEqual(got, want) || total != wantTotal {
						t.Fatalf("ListFlowReports = %+v, %d, want %+v, %d", got, total, want, wantTotal)
					}

					protocols, destinations, err := database.GetFlowReportStats(t.Context(), &filters)
					if err != nil {
						t.Fatalf("GetFlowReportStats: %v", err)
					}

					if !reflect.DeepEqual(protocols, wantProtocols) || !reflect.DeepEqual(destinations, wantDestinations) {
						t.Fatalf("GetFlowReportStats = %+v, %+v, want %+v, %+v", protocols, destinations, wantProtocols, wantDestinations)
					}
				})
			}
		}
	}
}
