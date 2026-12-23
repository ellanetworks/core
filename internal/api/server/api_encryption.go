// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/encryption"
	"github.com/ellanetworks/core/internal/encryption/keymanager"
	"github.com/ellanetworks/core/internal/logger"
)

type KeyRotation interface {
	RotateKeys(ctx context.Context) (keymanager.Status, error)
}

func RequireLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if isAPIToken(strings.TrimSpace(token)) {
			writeError(r.Context(), w, http.StatusForbidden, "This needs a login, not an API token", nil, logger.APILog)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func rotationStatus(err error) (int, string) {
	switch {
	case errors.Is(err, keymanager.ErrNotLeader):
		return http.StatusMisdirectedRequest, "This node is not the cluster leader"
	case errors.Is(err, db.ErrKeyChange):
		return http.StatusConflict, "A cluster key change is in progress: rotate the keys after it"
	case errors.Is(err, db.ErrKeysChanged):
		return http.StatusConflict, "The encryption keys changed meanwhile, retry"
	case errors.Is(err, keymanager.ErrRotationInProgress):
		return http.StatusConflict, "A rotation of the encryption keys is in progress"
	case errors.Is(err, db.ErrEncryptionMigrating), errors.Is(err, keymanager.ErrNotInitialized):
		return http.StatusConflict, "The stored secrets are not all encrypted yet: rotate the keys after the migration"
	case errors.Is(err, encryption.ErrLocked):
		return http.StatusServiceUnavailable, "The encryption keys are locked"
	default:
		return http.StatusInternalServerError, "Failed to rotate the encryption keys"
	}
}

func RotateEncryptionKeys(enc EncryptionNode) http.Handler {
	rotation, _ := enc.(KeyRotation)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rotation == nil {
			writeError(r.Context(), w, http.StatusServiceUnavailable, "Encryption at rest is not available", nil, logger.APILog)
			return
		}

		status, err := rotation.RotateKeys(r.Context())
		if err != nil {
			code, message := rotationStatus(err)
			writeError(r.Context(), w, code, message, err, logger.APILog)

			return
		}

		email, _ := r.Context().Value(contextKeyEmail).(string)

		logger.LogAuditEvent(r.Context(), keymanager.RotateEncryptionKeysAction, email, getClientIP(r),
			fmt.Sprintf("Encryption keys rotated to term %d", status.ActiveTerm))

		writeResponse(r.Context(), w, SuccessResponse{Message: "Encryption keys rotated"}, http.StatusOK, logger.APILog)
	})
}
