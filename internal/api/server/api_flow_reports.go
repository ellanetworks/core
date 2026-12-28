// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/dbwriter"
	"github.com/ellanetworks/core/internal/logger"
)

const (
	UpdateFlowReportsRetentionPolicyAction = "update_flow_reports_retention_policy"
	ClearFlowReportsAction                 = "clear_flow_reports"
)

type GetFlowReportsRetentionPolicyResponse struct {
	Days int `json:"days"`
}

type UpdateFlowReportsRetentionPolicyParams struct {
	Days int `json:"days"`
}

type FlowReport struct {
	ID              int    `json:"id"`
	SubscriberID    string `json:"subscriber_id"`
	RoamingPartner  string `json:"roaming_partner,omitempty"`
	SourceIP        string `json:"source_ip"`
	DestinationIP   string `json:"destination_ip"`
	SourcePort      uint16 `json:"source_port"`
	DestinationPort uint16 `json:"destination_port"`
	Protocol        uint8  `json:"protocol"`
	Packets         uint64 `json:"packets"`
	Bytes           uint64 `json:"bytes"`
	StartTime       string `json:"start_time"`
	EndTime         string `json:"end_time"`
	Direction       string `json:"direction"`
	Action          string `json:"action"`
}

type ListFlowReportsResponse struct {
	Items      []FlowReport `json:"items"`
	Page       int          `json:"page"`
	PerPage    int          `json:"per_page"`
	TotalCount int          `json:"total_count"`
}

// parseFlowReportFilters extracts query parameters and converts them to db.FlowReportFilters
func parseFlowReportFilters(r *http.Request) (*db.FlowReportFilters, error) {
	q := r.URL.Query()
	f := &db.FlowReportFilters{}

	if v := strings.TrimSpace(q.Get("subscriber_id")); v != "" {
		f.SubscriberID = &v
	}

	if v := strings.TrimSpace(q.Get("protocol")); v != "" {
		protoNum, err := strconv.ParseUint(v, 10, 8)
		if err != nil {
			return f, fmt.Errorf("invalid protocol number")
		}

		proto := uint8(protoNum)
		f.Protocol = &proto
	}

	if v := strings.TrimSpace(q.Get("source")); v != "" {
		ip, port, err := parseEndpointFilter(v)
		if err != nil {
			return f, fmt.Errorf("invalid source filter: %w", err)
		}

		if ip != "" {
			f.SourceIP = &ip
		}

		if port != nil {
			f.SourcePort = port
		}
	}

	if v := strings.TrimSpace(q.Get("destination")); v != "" {
		ip, port, err := parseEndpointFilter(v)
		if err != nil {
			return f, fmt.Errorf("invalid destination filter: %w", err)
		}

		if ip != "" {
			f.DestinationIP = &ip
		}

		if port != nil {
			f.DestinationPort = port
		}
	}

	if v := strings.TrimSpace(q.Get("direction")); v != "" {
		if v != "uplink" && v != "downlink" {
			return f, fmt.Errorf("invalid direction: must be 'uplink' or 'downlink'")
		}

		f.Direction = &v
	}

	// action: "allow" or "drop".
	// When absent, all flows are returned regardless of action.
	// When "allow", only accepted flows are returned.
	// When "drop", only dropped flows are returned.
	switch strings.TrimSpace(q.Get("action")) {
	case "":
		// Leave f.Action nil: no filter → return all flows.
	case "allow":
		allow := uint8(0)
		f.Action = &allow
	case "drop":
		drop := uint8(1)
		f.Action = &drop
	default:
		return f, fmt.Errorf("invalid action: must be 'allow' or 'drop'")
	}

	now := time.Now()

	start, end, err := parseTimeRange(q, now.AddDate(0, 0, -7), now)
	if err != nil {
		return f, err
	}

	rangeStart := dbwriter.EpochMillis(start)
	f.RangeStart = &rangeStart

	rangeEnd := dbwriter.EpochMillis(end)
	f.RangeEnd = &rangeEnd

	return f, nil
}

// GetFlowReportsRetentionPolicy returns the current retention policy for flow reports
func GetFlowReportsRetentionPolicy(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		policyDays, err := dbInstance.GetRetentionPolicy(ctx, db.CategoryFlowReports)
		if err != nil {
			writeError(ctx, w, http.StatusInternalServerError, "Failed to retrieve flow reports retention policy", err, logger.APILog)
			return
		}

		response := GetFlowReportsRetentionPolicyResponse{Days: policyDays}

		writeResponse(ctx, w, response, http.StatusOK, logger.APILog)
	})
}

// UpdateFlowReportsRetentionPolicy updates the retention policy for flow reports
func UpdateFlowReportsRetentionPolicy(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		email, ok := ctx.Value(contextKeyEmail).(string)
		if !ok {
			writeError(ctx, w, http.StatusInternalServerError, "Failed to get email", errors.New("missing email in context"), logger.APILog)
			return
		}

		var params UpdateFlowReportsRetentionPolicyParams
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			writeError(ctx, w, http.StatusBadRequest, "Invalid request body", err, logger.APILog)
			return
		}

		if !retentionDaysValid(params.Days) {
			writeError(ctx, w, http.StatusBadRequest, errRetentionDaysOutOfRange, nil, logger.APILog)
			return
		}

		updatedPolicy := &db.RetentionPolicy{
			Category: db.CategoryFlowReports,
			Days:     params.Days,
		}

		if err := dbInstance.SetRetentionPolicy(r.Context(), updatedPolicy); err != nil {
			writeError(ctx, w, http.StatusInternalServerError, "Failed to update flow reports retention policy", err, logger.APILog)
			return
		}

		writeResponse(ctx, w, SuccessResponse{Message: "Flow reports retention policy updated successfully"}, http.StatusOK, logger.APILog)
		logger.LogAuditEvent(r.Context(), UpdateFlowReportsRetentionPolicyAction, email, getClientIP(r), fmt.Sprintf("User updated flow reports retention policy to %d days", params.Days))
	})
}

// ListFlowReports returns a paginated list of flow reports with optional filtering
func ListFlowReports(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		q := r.URL.Query()

		filters, err := parseFlowReportFilters(r)
		if err != nil {
			writeError(ctx, w, http.StatusBadRequest, err.Error(), nil, logger.APILog)
			return
		}

		groupBy := q.Get("group_by")

		switch groupBy {
		case "day":
			reports, err := dbInstance.ListFlowReportsByDay(ctx, filters)
			if err != nil {
				writeError(ctx, w, http.StatusInternalServerError, "Failed to retrieve flow reports", err, logger.APILog)
				return
			}

			grouped := groupFlowReportsByDay(reports)

			writeResponse(ctx, w, grouped, http.StatusOK, logger.APILog)

			return
		case "subscriber":
			reports, err := dbInstance.ListFlowReportsBySubscriber(ctx, filters)
			if err != nil {
				writeError(ctx, w, http.StatusInternalServerError, "Failed to retrieve flow reports", err, logger.APILog)
				return
			}

			grouped := groupFlowReportsBySubscriber(reports)

			writeResponse(ctx, w, grouped, http.StatusOK, logger.APILog)

			return
		case "":
			// No group_by: return paginated list (default behavior)
		default:
			writeError(ctx, w, http.StatusBadRequest, "Invalid group_by parameter: must be 'day' or 'subscriber'", nil, logger.APILog)
			return
		}

		page := atoiDefault(q.Get("page"), 1)
		perPage := atoiDefault(q.Get("per_page"), 25)

		if page < 1 {
			writeError(ctx, w, http.StatusBadRequest, "page must be >= 1", nil, logger.APILog)
			return
		}

		if perPage < 1 || perPage > 100 {
			writeError(ctx, w, http.StatusBadRequest, "per_page must be between 1 and 100", nil, logger.APILog)
			return
		}

		reports, total, err := dbInstance.ListFlowReports(ctx, page, perPage, filters)
		if err != nil {
			writeError(ctx, w, http.StatusInternalServerError, "Failed to retrieve flow reports", err, logger.APILog)
			return
		}

		partners, err := roamingPartnersOf(ctx, dbInstance, reports, func(r dbwriter.FlowReport) string { return r.SubscriberID })
		if err != nil {
			writeError(ctx, w, http.StatusInternalServerError, "Failed to retrieve roamers", err, logger.APILog)
			return
		}

		items := make([]FlowReport, len(reports))
		for i, report := range reports {
			items[i] = dbFlowReportToAPI(report)
			items[i].RoamingPartner = partners[report.SubscriberID]
		}

		response := ListFlowReportsResponse{
			Items:      items,
			Page:       page,
			PerPage:    perPage,
			TotalCount: total,
		}

		writeResponse(ctx, w, response, http.StatusOK, logger.APILog)
	})
}

// ClearFlowReports deletes all flow reports from the database
func ClearFlowReports(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		email, ok := ctx.Value(contextKeyEmail).(string)
		if !ok {
			writeError(ctx, w, http.StatusInternalServerError, "Failed to get email", errors.New("missing email in context"), logger.APILog)
			return
		}

		if err := dbInstance.ClearFlowReports(r.Context()); err != nil {
			writeError(ctx, w, http.StatusInternalServerError, "Failed to clear flow reports", err, logger.APILog)
			return
		}

		writeResponse(ctx, w, SuccessResponse{Message: "All flow reports cleared successfully"}, http.StatusOK, logger.APILog)
		logger.LogAuditEvent(ctx, ClearFlowReportsAction, email, getClientIP(r), "User cleared all flow reports")
	})
}

// ── Stats endpoint ──────────────────────────────────

type FlowReportProtocolStat struct {
	Protocol uint8 `json:"protocol"`
	Count    int   `json:"count"`
}

type FlowReportIPStat struct {
	IP    string `json:"ip"`
	Count int    `json:"count"`
}

type FlowReportStatsResponse struct {
	Protocols             []FlowReportProtocolStat `json:"protocols"`
	TopDestinationsUplink []FlowReportIPStat       `json:"top_destinations_uplink"`
}

func GetFlowReportStats(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		filters, err := parseFlowReportFilters(r)
		if err != nil {
			writeError(ctx, w, http.StatusBadRequest, err.Error(), nil, logger.APILog)
			return
		}

		protocols, destinationsUplink, err := dbInstance.GetFlowReportStats(ctx, filters)
		if err != nil {
			writeError(ctx, w, http.StatusInternalServerError, "Failed to retrieve flow report stats", err, logger.APILog)
			return
		}

		protoStats := make([]FlowReportProtocolStat, len(protocols))
		for i, p := range protocols {
			protoStats[i] = FlowReportProtocolStat{Protocol: p.Protocol, Count: p.Count}
		}

		dstUplinkStats := make([]FlowReportIPStat, len(destinationsUplink))
		for i, d := range destinationsUplink {
			dstUplinkStats[i] = FlowReportIPStat{IP: d.IP, Count: d.Count}
		}

		response := FlowReportStatsResponse{
			Protocols:             protoStats,
			TopDestinationsUplink: dstUplinkStats,
		}
		writeResponse(ctx, w, response, http.StatusOK, logger.APILog)
	})
}

// parseEndpointFilter parses a source/destination filter value.
// Accepted formats:
//   - "1.2.3.4"        — IPv4 only
//   - "1.2.3.4:443"    — IPv4 + port
//   - "[::1]:443"       — IPv6 + port
//   - "::1"             — IPv6 only
//   - ":443"            — port only
func parseEndpointFilter(v string) (ip string, port *uint16, err error) {
	// Port-only: ":443"
	if strings.HasPrefix(v, ":") && !strings.Contains(v[1:], ":") {
		portNum, err := strconv.ParseUint(v[1:], 10, 16)
		if err != nil {
			return "", nil, fmt.Errorf("invalid port number")
		}

		p := uint16(portNum)

		return "", &p, nil
	}

	// Try host:port (handles "1.2.3.4:443", "[::1]:443")
	host, portStr, splitErr := net.SplitHostPort(v)
	if splitErr == nil {
		portNum, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil {
			return "", nil, fmt.Errorf("invalid port number")
		}

		if host != "" && net.ParseIP(host) == nil {
			return "", nil, fmt.Errorf("invalid IP address: %s", host)
		}

		p := uint16(portNum)

		return host, &p, nil
	}

	// IP only (no port)
	if net.ParseIP(v) == nil {
		return "", nil, fmt.Errorf("invalid IP address: %s", v)
	}

	return v, nil, nil
}

func dbFlowReportToAPI(r dbwriter.FlowReport) FlowReport {
	action := "allow"
	if r.Action != 0 {
		action = "drop"
	}

	return FlowReport{
		ID:              r.ID,
		SubscriberID:    r.SubscriberID,
		SourceIP:        r.SourceIP,
		DestinationIP:   r.DestinationIP,
		SourcePort:      r.SourcePort,
		DestinationPort: r.DestinationPort,
		Protocol:        r.Protocol,
		Packets:         r.Packets,
		Bytes:           r.Bytes,
		StartTime:       dbwriter.FormatEpochMillis(r.StartTime),
		EndTime:         dbwriter.FormatEpochMillis(r.EndTime),
		Direction:       r.Direction,
		Action:          action,
	}
}

// groupFlowReportsByDay groups flow reports by the UTC date of end_time.
// Returns an array of single-key maps where each key is a YYYY-MM-DD date string.
func groupFlowReportsByDay(reports []dbwriter.FlowReport) []map[string][]FlowReport {
	orderKeys := []string{}
	groups := map[string][]FlowReport{}

	for _, r := range reports {
		day := dbwriter.FromEpochMillis(r.EndTime).Format("2006-01-02")

		if _, exists := groups[day]; !exists {
			orderKeys = append(orderKeys, day)
		}

		groups[day] = append(groups[day], dbFlowReportToAPI(r))
	}

	result := make([]map[string][]FlowReport, len(orderKeys))
	for i, key := range orderKeys {
		result[i] = map[string][]FlowReport{key: groups[key]}
	}

	return result
}

// groupFlowReportsBySubscriber groups flow reports by subscriber_id.
// Returns an array of single-key maps where each key is a subscriber ID (IMSI).
func groupFlowReportsBySubscriber(reports []dbwriter.FlowReport) []map[string][]FlowReport {
	orderKeys := []string{}
	groups := map[string][]FlowReport{}

	for _, r := range reports {
		sub := r.SubscriberID

		if _, exists := groups[sub]; !exists {
			orderKeys = append(orderKeys, sub)
		}

		groups[sub] = append(groups[sub], dbFlowReportToAPI(r))
	}

	result := make([]map[string][]FlowReport, len(orderKeys))
	for i, key := range orderKeys {
		result[i] = map[string][]FlowReport{key: groups[key]}
	}

	return result
}
