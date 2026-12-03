// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"

	"github.com/ellanetworks/core/internal/encryption/keymanager"
	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

type ClusterKeys interface {
	JoinReply(ctx context.Context, offer *keymanager.JoinOffer) (*keymanager.JoinReply, error)
	KeyFileFor(ctx context.Context) (*keymanager.JoinReply, error)
	KeyFileSent(ctx context.Context, nodeID string)
}

type clusterKeysHolder struct {
	keys ClusterKeys
}

var clusterKeys atomic.Pointer[clusterKeysHolder]

func SetClusterKeys(keys ClusterKeys) {
	if keys == nil {
		clusterKeys.Store(nil)
		return
	}

	clusterKeys.Store(&clusterKeysHolder{keys: keys})
}

func loadClusterKeys() ClusterKeys {
	h := clusterKeys.Load()
	if h == nil {
		return nil
	}

	return h.keys
}

func clusterKeyStatus(err error) int {
	switch {
	case errors.Is(err, keymanager.ErrKeyRefused):
		return http.StatusPreconditionFailed
	case errors.Is(err, keymanager.ErrKeyUnavailable):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func writeClusterKeyError(ctx context.Context, w http.ResponseWriter, err error) {
	status := clusterKeyStatus(err)

	message := "cannot send the encryption key file"
	if status == http.StatusPreconditionFailed {
		message = err.Error()
	}

	writeError(ctx, w, status, message, err, logger.APILog)
}

func ClusterEncryptionKeyFile() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peerID, ok := peerNodeIDFromContext(r.Context())
		if !ok {
			writeError(r.Context(), w, http.StatusForbidden, "peer identity unavailable", nil, logger.APILog)
			return
		}

		keys := loadClusterKeys()
		if keys == nil {
			writeError(r.Context(), w, http.StatusServiceUnavailable, "cannot send the encryption key file", nil, logger.APILog)
			return
		}

		reply, err := keys.KeyFileFor(r.Context())
		if err != nil {
			writeClusterKeyError(r.Context(), w, err)
			return
		}

		defer clear(reply.KeyFile)

		body, err := json.Marshal(reply)
		if err != nil {
			writeError(r.Context(), w, http.StatusInternalServerError, "cannot send the encryption key file", err, logger.APILog)
			return
		}

		defer clear(body)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		if _, err := w.Write(body); err != nil {
			logger.APILog.Warn("Failed to send the encryption key file", zap.String("node", peerID), zap.Error(err))
			return
		}

		keys.KeyFileSent(r.Context(), peerID)
	})
}
