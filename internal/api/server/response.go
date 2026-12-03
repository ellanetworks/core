// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

type SuccessResponse struct {
	Message string `json:"message"`
}

type CreateSuccessResponse struct {
	Message string `json:"message"`
	ID      string `json:"id"` // UUIDv7 of created resource
}

type ErrorResponse struct {
	Error string `json:"error"`
}

type Response struct {
	Result any `json:"result,omitempty"`
}

func writeResponse(ctx context.Context, w http.ResponseWriter, v any, status int, l *zap.Logger) {
	log := logger.From(ctx, l)
	resp := Response{Result: v}

	respBytes, err := json.Marshal(&resp)
	if err != nil {
		log.Error("Error marshalling response", zap.Error(err))
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "application/json")

	w.WriteHeader(status)

	if _, err := w.Write(respBytes); err != nil {
		log.Error("Error writing response", zap.Error(err))
		w.WriteHeader(http.StatusInternalServerError)

		return
	}
}

// writeError is a helper function that logs errors and writes http response for errors.
// Transient Raft errors are upgraded to 503 regardless of the caller's status choice
// so individual handlers don't need to special-case ErrProposeTimeout.
func writeError(ctx context.Context, w http.ResponseWriter, status int, message string, err error, l *zap.Logger) {
	if errors.Is(err, db.ErrProposeTimeout) {
		status = http.StatusServiceUnavailable
		message = "raft commit timeout"
	}

	if errors.Is(err, db.ErrOutcomeUnknown) {
		status = http.StatusInternalServerError
		message = "write outcome unknown; verify state before retrying"
	}

	if errors.Is(err, db.ErrMigrationPending) {
		status = http.StatusServiceUnavailable
		message = "cluster is upgrading; feature unavailable until schema migration completes"

		w.Header().Set("Retry-After", "10")
	}

	if errors.Is(err, db.ErrStaleDataKey) {
		status = http.StatusServiceUnavailable
		message = "The encryption keys changed during the request"

		w.Header().Set("Retry-After", "1")
	}

	if status >= http.StatusInternalServerError && errors.Is(err, encryption.ErrLocked) {
		status = http.StatusServiceUnavailable
		message = "The encryption keys are locked"

		w.Header().Set("Retry-After", "5")
	}

	log := logger.From(ctx, l)
	if status >= 500 && status != http.StatusServiceUnavailable {
		log.Error(message, zap.Error(err))
	} else {
		log.Warn(message, zap.Error(err))
	}

	resp := ErrorResponse{Error: message}

	respBytes, err := json.Marshal(&resp)
	if err != nil {
		log.Error("Error marshalling error response", zap.Error(err))
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "application/json")

	w.WriteHeader(status)

	_, err = w.Write(respBytes)
	if err != nil {
		log.Error("Error writing error response", zap.Error(err))
	}
}
