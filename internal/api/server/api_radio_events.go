// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ellanetworks/core/decoder/ngap"
	"github.com/ellanetworks/core/decoder/s1ap"
	"github.com/ellanetworks/core/etsi"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/dbwriter"
	_ "github.com/ellanetworks/core/internal/decoder/lpp"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/models"
)

const (
	UpdateRadioEventRetentionPolicyAction = "update_network_log_retention_policy"
	UpdateRadioEventSettingsAction        = "update_radio_event_settings"
)

type RadioEventSettings struct {
	Enabled bool `json:"enabled"`
}

type GetRadioEventsRetentionPolicyResponse struct {
	Days int `json:"days"`
}

type UpdateRadioEventsRetentionPolicyParams struct {
	Days int `json:"days"`
}

type RadioEvent struct {
	ID             int    `json:"id"`
	Timestamp      string `json:"timestamp"`
	Protocol       string `json:"protocol"`
	MessageType    string `json:"message_type"`
	Direction      string `json:"direction"`
	Radio          string `json:"radio"`
	RadioRef       string `json:"radio_ref"`
	SubscriberID   string `json:"subscriber_id,omitempty"`
	RoamingPartner string `json:"roaming_partner,omitempty"`
	Address        string `json:"address"`
	Details        string `json:"details"`
}

type ListRadioEventsResponse struct {
	Items      []RadioEvent `json:"items"`
	Page       int          `json:"page"`
	PerPage    int          `json:"per_page"`
	TotalCount int          `json:"total_count"`
}

type GetRadioEventResponse struct {
	Raw     []byte `json:"raw"`
	Decoded any    `json:"decoded"`
}

func parseRadioEventFilters(r *http.Request) (*db.RadioEventFilters, error) {
	q := r.URL.Query()
	f := &db.RadioEventFilters{}

	if v := strings.TrimSpace(q.Get("protocol")); v != "" {
		if len(v) > 64 {
			return f, fmt.Errorf("protocol filter too long (max 64 characters)")
		}

		f.Protocol = &v
	}

	if v := strings.TrimSpace(q.Get("direction")); v != "" {
		v = strings.ToLower(v)
		if v != "inbound" && v != "outbound" {
			return f, fmt.Errorf("invalid direction")
		}

		f.Direction = &v
	}

	if v := strings.TrimSpace(q.Get("radio")); v != "" {
		ranID, err := models.ParseRanNodeRef(v)
		if err != nil {
			return f, fmt.Errorf("invalid radio: %w", err)
		}

		ref, ok := ranID.Ref()
		if !ok {
			return f, fmt.Errorf("invalid radio: %q carries no node identity", v)
		}

		f.RadioRef = &ref
	}

	if v := strings.TrimSpace(q.Get("message_type")); v != "" {
		if len(v) > 128 {
			return f, fmt.Errorf("message_type filter too long (max 128 characters)")
		}

		f.MessageType = &v
	}

	if v := strings.TrimSpace(q.Get("subscriber_id")); v != "" {
		if _, err := etsi.NewSUPIFromIMSI(v); err != nil {
			return f, fmt.Errorf("invalid subscriber_id: %w", err)
		}

		f.IMSI = &v
	}

	start, end, err := parseTimeRange(q, time.Time{}, time.Time{})
	if err != nil {
		return f, err
	}

	if !start.IsZero() {
		v := dbwriter.EpochMillis(start)
		f.TimestampFrom = &v
	}

	if !end.IsZero() {
		v := dbwriter.EpochMillis(end)
		f.TimestampTo = &v
	}

	return f, nil
}

func GetRadioEventRetentionPolicy(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		policyDays, err := dbInstance.GetRetentionPolicy(ctx, db.CategoryRadioLogs)
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to retrieve radio event retention policy", err, logger.APILog)
			return
		}

		response := GetRadioEventsRetentionPolicyResponse{Days: policyDays}

		writeResponse(r.Context(), w, response, http.StatusOK, logger.APILog)
	})
}

func UpdateRadioEventRetentionPolicy(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		email, ok := r.Context().Value(contextKeyEmail).(string)
		if !ok {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get email", errors.New("missing email in context"), logger.APILog)
			return
		}

		var params UpdateRadioEventsRetentionPolicyParams
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid request body", err, logger.APILog)
			return
		}

		if !retentionDaysValid(params.Days) {
			writeError(r.Context(), w, http.StatusBadRequest, errRetentionDaysOutOfRange, nil, logger.APILog)
			return
		}

		updatedPolicy := &db.RetentionPolicy{
			Category: db.CategoryRadioLogs,
			Days:     params.Days,
		}

		if err := dbInstance.SetRetentionPolicy(r.Context(), updatedPolicy); err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to update radio event retention policy", err, logger.APILog)
			return
		}

		writeResponse(r.Context(), w, SuccessResponse{Message: "Radio event retention policy updated successfully"}, http.StatusOK, logger.APILog)
		logger.LogAuditEvent(r.Context(), UpdateRadioEventRetentionPolicyAction, email, getClientIP(r), fmt.Sprintf("User updated radio event retention policy to %d days", params.Days))
	})
}

func ListRadioEvents(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		page := atoiDefault(q.Get("page"), 1)
		perPage := atoiDefault(q.Get("per_page"), 25)

		if page < 1 {
			writeError(r.Context(), w, http.StatusBadRequest, "page must be >= 1", nil, logger.APILog)
			return
		}

		if perPage < 1 || perPage > 100 {
			writeError(r.Context(), w, http.StatusBadRequest, "per_page must be between 1 and 100", nil, logger.APILog)
			return
		}

		ctx := r.Context()

		filters, err := parseRadioEventFilters(r)
		if err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, err.Error(), nil, logger.APILog)
			return
		}

		logs, total, err := dbInstance.ListRadioEvents(ctx, page, perPage, filters)
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to retrieve radio events", err, logger.APILog)
			return
		}

		partners, err := roamingPartnersOf(ctx, dbInstance, logs, func(l dbwriter.RadioEvent) string { return l.IMSI })
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to retrieve roamers", err, logger.APILog)
			return
		}

		items := make([]RadioEvent, len(logs))
		for i, log := range logs {
			items[i] = RadioEvent{
				ID:             log.ID,
				Timestamp:      dbwriter.FormatEpochMillis(log.Timestamp),
				Protocol:       log.Protocol,
				MessageType:    log.MessageType,
				Direction:      log.Direction,
				Radio:          log.RadioName,
				RadioRef:       log.RadioRef,
				SubscriberID:   log.IMSI,
				RoamingPartner: partners[log.IMSI],
				Address:        log.RemoteAddress,
				Details:        log.Details,
			}
		}

		response := ListRadioEventsResponse{
			Items:      items,
			Page:       page,
			PerPage:    perPage,
			TotalCount: total,
		}

		writeResponse(r.Context(), w, response, http.StatusOK, logger.APILog)
	})
}

func GetRadioEvent(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		networkIDStr := r.PathValue("id")

		networkID, err := strconv.Atoi(networkIDStr)
		if err != nil || networkID < 1 {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid radio event ID", err, logger.APILog)
			return
		}

		networkLog, err := dbInstance.GetRadioEventByID(ctx, networkID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				writeError(r.Context(), w, http.StatusNotFound, "Radio event not found", nil, logger.APILog)
				return
			}

			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to retrieve radio event", err, logger.APILog)

			return
		}

		response := GetRadioEventResponse{
			Raw: networkLog.Raw,
		}

		switch networkLog.Protocol {
		case string(logger.NGAPNetworkProtocol):
			response.Decoded = ngap.DecodeNGAPMessage(networkLog.Raw)
		case string(logger.S1APNetworkProtocol):
			response.Decoded = s1ap.DecodeS1APMessage(networkLog.Raw)
		}

		writeResponse(r.Context(), w, response, http.StatusOK, logger.APILog)
	})
}

func GetRadioEventSettings(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enabled, err := dbInstance.IsRadioEventsEnabled(r.Context())
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to retrieve radio event settings", err, logger.APILog)
			return
		}

		writeResponse(r.Context(), w, RadioEventSettings{Enabled: enabled}, http.StatusOK, logger.APILog)
	})
}

func UpdateRadioEventSettings(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		email, ok := r.Context().Value(contextKeyEmail).(string)
		if !ok {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get email", errors.New("missing email in context"), logger.APILog)
			return
		}

		var params RadioEventSettings
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid request body", err, logger.APILog)
			return
		}

		if err := dbInstance.UpdateRadioEventSettings(r.Context(), params.Enabled); err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to update radio event settings", err, logger.APILog)
			return
		}

		writeResponse(r.Context(), w, SuccessResponse{Message: "Radio event settings updated successfully"}, http.StatusOK, logger.APILog)
		logger.LogAuditEvent(r.Context(), UpdateRadioEventSettingsAction, email, getClientIP(r), fmt.Sprintf("User updated radio event settings: enabled=%t", params.Enabled))
	})
}

func ClearRadioEvents(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		email, ok := r.Context().Value(contextKeyEmail).(string)
		if !ok {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get email", errors.New("missing email in context"), logger.APILog)
			return
		}

		if err := dbInstance.ClearRadioEvents(r.Context()); err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to clear radio events", err, logger.APILog)
			return
		}

		writeResponse(r.Context(), w, SuccessResponse{Message: "All radio events cleared successfully"}, http.StatusOK, logger.APILog)
		logger.LogAuditEvent(r.Context(), "clear_network_logs", email, getClientIP(r), "User cleared all radio events")
	})
}
