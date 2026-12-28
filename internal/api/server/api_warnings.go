// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/logger"
	"github.com/ellanetworks/core/internal/pws"
)

const (
	CreateWarningAction = "create_warning"
	CancelWarningAction = "cancel_warning"
)

type WarningTrackingArea struct {
	Mcc string `json:"mcc"`
	Mnc string `json:"mnc"`
	Tac string `json:"tac"`
}

type CreateWarningRequest struct {
	MessageIdentifier  uint16                `json:"message_identifier"`
	Text               string                `json:"text"`
	EmergencyUserAlert *bool                 `json:"emergency_user_alert,omitempty"`
	Popup              *bool                 `json:"popup,omitempty"`
	RepetitionPeriod   uint32                `json:"repetition_period"`
	NumberOfBroadcasts uint16                `json:"number_of_broadcasts"`
	TrackingAreas      []WarningTrackingArea `json:"tracking_areas"`
}

type WarningResponse struct {
	ID                 string                `json:"id"`
	MessageIdentifier  uint16                `json:"message_identifier"`
	SerialNumber       uint16                `json:"serial_number"`
	Text               string                `json:"text"`
	EmergencyUserAlert bool                  `json:"emergency_user_alert"`
	Popup              bool                  `json:"popup"`
	RepetitionPeriod   uint32                `json:"repetition_period"`
	NumberOfBroadcasts uint16                `json:"number_of_broadcasts"`
	TrackingAreas      []WarningTrackingArea `json:"tracking_areas"`
	State              pws.State             `json:"state"`
	CreatedAt          string                `json:"created_at"`
	CancelledAt        *string               `json:"cancelled_at,omitempty"`
}

func warningToResponse(m *db.WarningMessage, now time.Time) WarningResponse {
	w := m.Warning()

	resp := WarningResponse{
		ID:                 m.ID,
		MessageIdentifier:  m.MessageIdentifier,
		SerialNumber:       m.SerialNumber,
		Text:               m.Text,
		EmergencyUserAlert: m.EmergencyUserAlert,
		Popup:              m.Popup,
		RepetitionPeriod:   m.RepetitionPeriod,
		NumberOfBroadcasts: m.NumberOfBroadcasts,
		TrackingAreas:      make([]WarningTrackingArea, 0, len(m.TrackingAreas)),
		State:              w.State(now),
		CreatedAt:          w.CreatedAt.UTC().Format(time.RFC3339),
	}

	for _, t := range m.TrackingAreas {
		resp.TrackingAreas = append(resp.TrackingAreas, WarningTrackingArea(t))
	}

	if w.CancelledAt != nil {
		at := w.CancelledAt.UTC().Format(time.RFC3339)
		resp.CancelledAt = &at
	}

	return resp
}

func (req *CreateWarningRequest) toModel(now time.Time) (*db.WarningMessage, error) {
	m := &db.WarningMessage{
		MessageIdentifier:  req.MessageIdentifier,
		Text:               req.Text,
		RepetitionPeriod:   req.RepetitionPeriod,
		NumberOfBroadcasts: req.NumberOfBroadcasts,
		TrackingAreas:      make([]db.WarningTrackingArea, 0, len(req.TrackingAreas)),
		CreatedAt:          now.Unix(),
	}

	if pws.IsETWS(req.MessageIdentifier) {
		m.EmergencyUserAlert = req.EmergencyUserAlert == nil || *req.EmergencyUserAlert
		m.Popup = req.Popup == nil || *req.Popup
	} else if req.EmergencyUserAlert != nil || req.Popup != nil {
		return nil, errors.New("emergency_user_alert and popup apply only to ETWS message identifiers")
	}

	seen := make(map[WarningTrackingArea]bool, len(req.TrackingAreas))

	for _, t := range req.TrackingAreas {
		if !isValidMcc(t.Mcc) || !isValidMnc(t.Mnc) {
			return nil, fmt.Errorf("invalid PLMN %s-%s in tracking_areas", t.Mcc, t.Mnc)
		}

		if !isValidTac(t.Tac) {
			return nil, fmt.Errorf("invalid tac %q in tracking_areas: must be 6 hexadecimal digits", t.Tac)
		}

		if seen[t] {
			continue
		}

		seen[t] = true

		m.TrackingAreas = append(m.TrackingAreas, db.WarningTrackingArea(t))
	}

	w := m.Warning()
	if err := w.Validate(); err != nil {
		return nil, err
	}

	return m, nil
}

func ListWarnings(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		warnings, err := dbInstance.ListWarningMessages(r.Context())
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to list warnings", err, logger.APILog)
			return
		}

		now := time.Now()

		items := make([]WarningResponse, 0, len(warnings))
		for i := range warnings {
			items = append(items, warningToResponse(&warnings[i], now))
		}

		writeResponse(r.Context(), w, items, http.StatusOK, logger.APILog)
	})
}

func GetWarning(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m, err := dbInstance.GetWarningMessage(r.Context(), r.PathValue("id"))
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				writeError(r.Context(), w, http.StatusNotFound, "Warning not found", nil, logger.APILog)
				return
			}

			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get warning", err, logger.APILog)

			return
		}

		writeResponse(r.Context(), w, warningToResponse(m, time.Now()), http.StatusOK, logger.APILog)
	})
}

func CreateWarning(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		email, ok := r.Context().Value(contextKeyEmail).(string)
		if !ok {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get email", errors.New("missing email in context"), logger.APILog)
			return
		}

		var req CreateWarningRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, "Invalid request body", err, logger.APILog)
			return
		}

		model, err := req.toModel(time.Now())
		if err != nil {
			writeError(r.Context(), w, http.StatusBadRequest, err.Error(), err, logger.APILog)
			return
		}

		if err := dbInstance.CreateWarningMessage(r.Context(), model); err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to create warning", err, logger.APILog)
			return
		}

		writeResponse(r.Context(), w, CreateSuccessResponse{Message: "Warning created", ID: model.ID}, http.StatusCreated, logger.APILog)

		logger.LogAuditEvent(r.Context(), CreateWarningAction, email, getClientIP(r),
			fmt.Sprintf("User created warning %s with message identifier %d and serial number %d", model.ID, model.MessageIdentifier, model.SerialNumber))
	})
}

func CancelWarning(dbInstance *db.Database) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		email, ok := r.Context().Value(contextKeyEmail).(string)
		if !ok {
			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to get email", errors.New("missing email in context"), logger.APILog)
			return
		}

		id := r.PathValue("id")

		if err := dbInstance.CancelWarningMessage(r.Context(), id, time.Now().Unix()); err != nil {
			if errors.Is(err, db.ErrNotFound) {
				writeError(r.Context(), w, http.StatusNotFound, "Warning not found", nil, logger.APILog)
				return
			}

			writeError(r.Context(), w, http.StatusInternalServerError, "Failed to cancel warning", err, logger.APILog)

			return
		}

		writeResponse(r.Context(), w, SuccessResponse{Message: "Warning cancelled"}, http.StatusOK, logger.APILog)

		logger.LogAuditEvent(r.Context(), CancelWarningAction, email, getClientIP(r), fmt.Sprintf("User cancelled warning %s", id))
	})
}
