// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/cluster/listener"
	"github.com/ellanetworks/core/internal/db"
	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

// dropPinForRemovedNode deletes the removed node's
// cluster_node_certs row and closes any in-flight connections
// whose peer cert matches the dropped pin. Once the deletion
// replicates, peer listeners reject the removed node's
// handshakes, except on the HTTP ALPN, where they answer 410.
func dropPinForRemovedNode(ctx context.Context, dbInstance *db.Database, ln *listener.Listener, nodeID string) {
	fingerprint, err := pinnedFingerprint(ctx, dbInstance, nodeID)
	if err != nil {
		logger.APILog.Warn("revocation: list pins failed",
			zap.String("node_id", nodeID), zap.Error(err))

		return
	}

	if fingerprint == "" {
		// nodeID has no pin: either previously removed or never registered.
		return
	}

	if err := dbInstance.DeleteClusterNodeCert(ctx, nodeID); err != nil {
		logger.APILog.Warn("revocation: delete pin failed",
			zap.String("node_id", nodeID), zap.Error(err))

		return
	}

	if ln == nil {
		return
	}

	if closed := ln.CloseByPeerFingerprint(fingerprint); closed > 0 {
		logger.APILog.Info("revocation: closed active cluster connections after member removal",
			zap.String("node_id", nodeID),
			zap.String("fingerprint", fingerprint),
			zap.Int("closed", closed))
	}
}

func pinnedFingerprint(ctx context.Context, dbInstance *db.Database, nodeID string) (string, error) {
	rows, err := dbInstance.ListClusterNodeCerts(ctx)
	if err != nil {
		return "", err
	}

	for _, r := range rows {
		if r.NodeID == nodeID {
			return r.Fingerprint, nil
		}
	}

	return "", nil
}

func tombstoneRemovedNode(ctx context.Context, dbInstance *db.Database, nodeID string) error {
	if srv := dbInstance.RaftServer(nodeID); srv != nil && srv.Suffrage == "voter" {
		if err := dbInstance.DemoteVoter(nodeID); err != nil {
			return err
		}
	}

	fingerprint, err := pinnedFingerprint(ctx, dbInstance, nodeID)
	if err != nil {
		return fmt.Errorf("look up the pin of node %s: %w", nodeID, err)
	}

	if fingerprint == "" {
		return nil
	}

	err = dbInstance.RecordRemovedClusterNode(ctx, &db.RemovedClusterNode{NodeID: nodeID, Fingerprint: fingerprint, RemovedAt: time.Now().Unix()})
	if errors.Is(err, db.ErrMigrationPending) {
		logger.APILog.Warn("Removing a node before every member runs a version that records removed nodes; the removed node will not be told it was removed",
			zap.String("node_id", nodeID))

		return nil
	}

	return err
}
