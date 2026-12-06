// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"errors"
	"fmt"
)

const ClusterRemovedNodesTableName = "cluster_removed_nodes"

const (
	listRemovedNodesSQL  = "SELECT nodeID, fingerprint, removedAt FROM " + ClusterRemovedNodesTableName + " ORDER BY nodeID ASC"
	recordRemovedNodeSQL = "INSERT INTO " + ClusterRemovedNodesTableName + " (nodeID, fingerprint, removedAt) VALUES (?, ?, ?) ON CONFLICT(nodeID) DO UPDATE SET fingerprint=excluded.fingerprint, removedAt=excluded.removedAt"
)

const RemovedNodesSchema = 34

type RemovedClusterNode struct {
	NodeID      string
	Fingerprint string
	RemovedAt   int64
}

func (db *Database) ListRemovedClusterNodes(ctx context.Context) (_ []RemovedClusterNode, err error) {
	if errors.Is(db.checkOpSchema(RemovedNodesSchema), ErrMigrationPending) {
		return nil, nil
	}

	ctx, finish := startDBQuery(ctx, ClusterRemovedNodesTableName, "SELECT")
	defer func() { finish(err) }()

	rows, err := queryAll(ctx, db.reader(), listRemovedNodesSQL, scanRemovedClusterNode)
	if err != nil {
		return nil, fmt.Errorf("list removed cluster nodes: %w", err)
	}

	return rows, nil
}

func (db *Database) RecordRemovedClusterNode(ctx context.Context, r *RemovedClusterNode) (err error) {
	ctx, finish := startDBQuery(ctx, ClusterRemovedNodesTableName, "UPSERT")
	defer func() { finish(err) }()

	node, err := payloadNodeID(r.NodeID)
	if err != nil {
		return err
	}

	_, err = opRecordRemovedNode.Invoke(ctx, db, &RemovedClusterNode{
		NodeID:      string(node),
		Fingerprint: r.Fingerprint,
		RemovedAt:   r.RemovedAt,
	})

	return err
}

func (db *Database) applyRecordRemovedNode(ctx context.Context, r *RemovedClusterNode) (any, error) {
	if _, err := db.runner(ctx).ExecContext(ctx, recordRemovedNodeSQL, r.NodeID, r.Fingerprint, r.RemovedAt); err != nil {
		return nil, err
	}

	return nil, nil
}

func scanRemovedClusterNode(row scanner) (RemovedClusterNode, error) {
	var v RemovedClusterNode

	if err := row.Scan(&v.NodeID, &v.Fingerprint, &v.RemovedAt); err != nil {
		return RemovedClusterNode{}, err
	}

	return v, nil
}
