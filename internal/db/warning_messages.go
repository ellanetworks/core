// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/models"
	"github.com/ellanetworks/core/internal/pws"
	"github.com/google/uuid"
)

const WarningMessagesTableName = "warning_messages"

const warningMessagesSchema = 35

const warningMessageColumns = "id, messageIdentifier, serialNumber, text, emergencyUserAlert, popup, repetitionPeriod, numberOfBroadcasts, trackingAreas, createdAt, cancelledAt"

const (
	insertWarningMessageSQL      = "INSERT INTO " + WarningMessagesTableName + " (" + warningMessageColumns + ") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)"
	getWarningMessageSQL         = "SELECT " + warningMessageColumns + " FROM " + WarningMessagesTableName + " WHERE id==?"
	listWarningMessagesSQL       = "SELECT " + warningMessageColumns + " FROM " + WarningMessagesTableName + " ORDER BY createdAt DESC, id DESC"
	lastWarningSerialNumberSQL   = "SELECT serialNumber FROM " + WarningMessagesTableName + " WHERE messageIdentifier==? ORDER BY createdAt DESC, id DESC LIMIT 1"
	cancelWarningMessageSQL      = "UPDATE " + WarningMessagesTableName + " SET cancelledAt=? WHERE id==? AND cancelledAt IS NULL"
	activeWarningSerialsSQL      = "SELECT serialNumber, repetitionPeriod, numberOfBroadcasts, createdAt FROM " + WarningMessagesTableName + " WHERE messageIdentifier==? AND cancelledAt IS NULL"
	warningMessageCancelledAtSQL = "SELECT cancelledAt FROM " + WarningMessagesTableName + " WHERE id==?"
)

type WarningTrackingArea struct {
	Mcc string `json:"mcc"`
	Mnc string `json:"mnc"`
	Tac string `json:"tac"`
}

type WarningMessage struct {
	ID                 string                `json:"id"`
	MessageIdentifier  uint16                `json:"message_identifier"`
	SerialNumber       uint16                `json:"serial_number"`
	Text               string                `json:"text"`
	EmergencyUserAlert bool                  `json:"emergency_user_alert"`
	Popup              bool                  `json:"popup"`
	RepetitionPeriod   uint32                `json:"repetition_period"`
	NumberOfBroadcasts uint16                `json:"number_of_broadcasts"`
	TrackingAreas      []WarningTrackingArea `json:"tracking_areas"`
	CreatedAt          int64                 `json:"created_at"`
	CancelledAt        *int64                `json:"cancelled_at"`
}

type cancelWarningPayload struct {
	ID          string `json:"id"`
	CancelledAt int64  `json:"cancelled_at"`
}

func (db *Database) CreateWarningMessage(ctx context.Context, w *WarningMessage) (err error) {
	ctx, finish := startDBQuery(ctx, WarningMessagesTableName, "INSERT")
	defer func() { finish(err) }()

	if w.ID == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("generate warning message id: %w", err)
		}

		w.ID = id.String()
	}

	serial, err := opCreateWarningMessage.Invoke(ctx, db, w)
	if err != nil {
		return err
	}

	w.SerialNumber = serial

	return nil
}

func (db *Database) GetWarningMessage(ctx context.Context, id string) (_ *WarningMessage, err error) {
	ctx, finish := startDBQuery(ctx, WarningMessagesTableName, "SELECT")
	defer func() { finish(err) }()

	w, err := scanWarningMessage(db.reader().QueryRowContext(ctx, getWarningMessageSQL, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, fmt.Errorf("query failed: %w", err)
	}

	return &w, nil
}

func (db *Database) ListWarningMessages(ctx context.Context) (_ []WarningMessage, err error) {
	ctx, finish := startDBQuery(ctx, WarningMessagesTableName, "SELECT")
	defer func() { finish(err) }()

	out, err := queryAll(ctx, db.reader(), listWarningMessagesSQL, scanWarningMessage)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return out, nil
}

func (db *Database) CancelWarningMessage(ctx context.Context, id string, cancelledAt int64) (err error) {
	ctx, finish := startDBQuery(ctx, WarningMessagesTableName, "UPDATE")
	defer func() { finish(err) }()

	_, err = opCancelWarningMessage.Invoke(ctx, db, &cancelWarningPayload{ID: id, CancelledAt: cancelledAt})

	return err
}

func (db *Database) applyCreateWarningMessage(ctx context.Context, w *WarningMessage) (any, error) {
	areas, err := json.Marshal(w.TrackingAreas)
	if err != nil {
		return nil, fmt.Errorf("marshal tracking areas: %w", err)
	}

	var previous *uint16

	var last uint16

	err = db.runner(ctx).QueryRowContext(ctx, lastWarningSerialNumberSQL, w.MessageIdentifier).Scan(&last)

	switch {
	case err == nil:
		previous = &last
	case !errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("query failed: %w", err)
	}

	taken, err := db.activeWarningSerials(ctx, w)
	if err != nil {
		return nil, err
	}

	serial := pws.NextSerialNumber(w.MessageIdentifier, previous, w.EmergencyUserAlert, w.Popup)

	for range len(taken) {
		if !taken[serial] {
			break
		}

		serial = pws.NextSerialNumber(w.MessageIdentifier, &serial, w.EmergencyUserAlert, w.Popup)
	}

	if taken[serial] {
		return nil, fmt.Errorf("every serial number of message identifier %d is held by an active warning", w.MessageIdentifier)
	}

	if _, err := db.runner(ctx).ExecContext(ctx, insertWarningMessageSQL, w.ID, w.MessageIdentifier, serial, w.Text, w.EmergencyUserAlert, w.Popup, w.RepetitionPeriod, w.NumberOfBroadcasts, string(areas), w.CreatedAt); err != nil {
		if isUniqueNameError(err) {
			return nil, ErrAlreadyExists
		}

		return nil, fmt.Errorf("query failed: %w", err)
	}

	return serial, nil
}

func (db *Database) applyCancelWarningMessage(ctx context.Context, p *cancelWarningPayload) (any, error) {
	var cancelledAt sql.NullInt64

	err := db.runner(ctx).QueryRowContext(ctx, warningMessageCancelledAtSQL, p.ID).Scan(&cancelledAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, fmt.Errorf("query failed: %w", err)
	}

	if cancelledAt.Valid {
		return nil, nil
	}

	if _, err := db.runner(ctx).ExecContext(ctx, cancelWarningMessageSQL, p.CancelledAt, p.ID); err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return nil, nil
}

func scanWarningMessage(row scanner) (WarningMessage, error) {
	var (
		w           WarningMessage
		areas       string
		cancelledAt sql.NullInt64
	)

	if err := row.Scan(&w.ID, &w.MessageIdentifier, &w.SerialNumber, &w.Text, &w.EmergencyUserAlert, &w.Popup, &w.RepetitionPeriod, &w.NumberOfBroadcasts, &areas, &w.CreatedAt, &cancelledAt); err != nil {
		return WarningMessage{}, err
	}

	if err := json.Unmarshal([]byte(areas), &w.TrackingAreas); err != nil {
		return WarningMessage{}, fmt.Errorf("decode tracking areas: %w", err)
	}

	if cancelledAt.Valid {
		w.CancelledAt = &cancelledAt.Int64
	}

	return w, nil
}

func (w *WarningMessage) Warning() pws.Warning {
	out := pws.Warning{
		ID:                 w.ID,
		MessageIdentifier:  w.MessageIdentifier,
		SerialNumber:       w.SerialNumber,
		Text:               w.Text,
		EmergencyUserAlert: w.EmergencyUserAlert,
		Popup:              w.Popup,
		RepetitionPeriod:   w.RepetitionPeriod,
		NumberOfBroadcasts: w.NumberOfBroadcasts,
		CreatedAt:          time.Unix(w.CreatedAt, 0),
	}

	for _, t := range w.TrackingAreas {
		out.TrackingAreas = append(out.TrackingAreas, models.Tai{PlmnID: &models.PlmnID{Mcc: t.Mcc, Mnc: t.Mnc}, Tac: t.Tac})
	}

	if w.CancelledAt != nil {
		at := time.Unix(*w.CancelledAt, 0)
		out.CancelledAt = &at
	}

	return out
}

func (db *Database) ListWarnings(ctx context.Context) ([]pws.Warning, error) {
	rows, err := db.ListWarningMessages(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]pws.Warning, 0, len(rows))
	for i := range rows {
		out = append(out, rows[i].Warning())
	}

	return out, nil
}

func (db *Database) activeWarningSerials(ctx context.Context, w *WarningMessage) (map[uint16]bool, error) {
	rows, err := db.runner(ctx).QueryContext(ctx, activeWarningSerialsSQL, w.MessageIdentifier)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	defer func() { _ = rows.Close() }()

	at := time.Unix(w.CreatedAt, 0)
	taken := map[uint16]bool{}

	for rows.Next() {
		var (
			other     pws.Warning
			createdAt int64
		)

		if err := rows.Scan(&other.SerialNumber, &other.RepetitionPeriod, &other.NumberOfBroadcasts, &createdAt); err != nil {
			return nil, fmt.Errorf("scan failed: %w", err)
		}

		other.CreatedAt = time.Unix(createdAt, 0)

		if other.State(at) == pws.StateActive {
			taken[other.SerialNumber] = true
		}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return taken, nil
}
