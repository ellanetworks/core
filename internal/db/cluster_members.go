// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/ellanetworks/core/internal/pki"
)

const ClusterMembersTableName = "cluster_members"

const (
	DrainStateActive   = "active"
	DrainStateDraining = "draining"
	DrainStateDrained  = "drained"
)

const (
	listClusterMembersSQL  = "SELECT nodeID, amfPointer, displayName, apiAddress, binaryVersion, drainState, drainUpdatedAt FROM " + ClusterMembersTableName + " ORDER BY nodeID ASC"
	getClusterMemberSQL    = "SELECT nodeID, amfPointer, displayName, apiAddress, binaryVersion, drainState, drainUpdatedAt FROM " + ClusterMembersTableName + " WHERE nodeID==?"
	upsertClusterMemberSQL = "INSERT INTO " + ClusterMembersTableName + " (nodeID, amfPointer, displayName, apiAddress, binaryVersion) VALUES (?, ?, ?, ?, ?) ON CONFLICT(nodeID) DO UPDATE SET amfPointer=excluded.amfPointer, apiAddress=?, binaryVersion=?"
	deleteClusterMemberSQL = "DELETE FROM " + ClusterMembersTableName + " WHERE nodeID==?"
	countClusterMembersSQL = "SELECT COUNT(*) FROM " + ClusterMembersTableName
	getDrainStateSQL       = "SELECT drainState FROM " + ClusterMembersTableName + " WHERE nodeID==?"
	setDrainStateSQL       = "UPDATE " + ClusterMembersTableName + " SET drainState=?, drainUpdatedAt=? WHERE nodeID==?"
	setDisplayNameSQL      = "UPDATE " + ClusterMembersTableName + " SET displayName=? WHERE nodeID==?"

	listMemberEncryptionKeysSQL = "SELECT nodeID, encryptionKey FROM " + ClusterMembersTableName
	setMemberEncryptionKeySQL   = "UPDATE " + ClusterMembersTableName + " SET encryptionKey=? WHERE nodeID==?"
)

const maxEncryptionKeyLength = 255

const (
	DefaultAMFPointer = 1
	MaxAMFPointer     = 63
)

type ClusterMember struct {
	NodeID         string
	AMFPointer     int
	DisplayName    string
	APIAddress     string
	BinaryVersion  string
	DrainState     string
	DrainUpdatedAt int64
}

func IsValidDrainState(s string) bool {
	switch s {
	case DrainStateActive, DrainStateDraining, DrainStateDrained:
		return true
	}

	return false
}

func (db *Database) ListClusterMembers(ctx context.Context) (_ []ClusterMember, err error) {
	ctx, finish := startDBQuery(ctx, ClusterMembersTableName, "SELECT")
	defer func() { finish(err) }()

	members, err := queryAll(ctx, db.reader(), listClusterMembersSQL, scanClusterMember)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return members, nil
}

func (db *Database) GetClusterMember(ctx context.Context, nodeID string) (_ *ClusterMember, err error) {
	ctx, finish := startDBQuery(ctx, ClusterMembersTableName, "SELECT")
	defer func() { finish(err) }()

	row, err := scanClusterMember(db.reader().QueryRowContext(ctx, getClusterMemberSQL, nodeID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, fmt.Errorf("query failed: %w", err)
	}

	return &row, nil
}

func (db *Database) LocalNodeDrainEligible(ctx context.Context) (bool, error) {
	if !db.ClusterEnabled() {
		return true, nil
	}

	member, err := db.GetClusterMember(ctx, db.RaftID())
	if err != nil {
		return false, err
	}

	return member.DrainState == "" || member.DrainState == DrainStateActive, nil
}

func (db *Database) UpsertClusterMember(ctx context.Context, member *ClusterMember) (err error) {
	ctx, finish := startDBQuery(ctx, ClusterMembersTableName, "UPSERT")
	defer func() { finish(err) }()

	_, err = opUpsertClusterMember.Invoke(ctx, db, member)
	if err != nil {
		return err
	}

	return nil
}

func (db *Database) DeleteClusterMember(ctx context.Context, nodeID string) (err error) {
	ctx, finish := startDBQuery(ctx, ClusterMembersTableName, "DELETE")
	defer func() { finish(err) }()

	node, err := payloadNodeID(nodeID)
	if err != nil {
		return err
	}

	_, err = opDeleteClusterMember.Invoke(ctx, db, &nodeIDPayload{Value: node})
	if err != nil {
		return err
	}

	return nil
}

func normalizeDrainState(s string) string {
	if s == "" {
		return DrainStateActive
	}

	return s
}

func drainTransitionAllowed(current string, target string) bool {
	switch target {
	case DrainStateDraining:
		return normalizeDrainState(current) == DrainStateActive
	case DrainStateDrained:
		return normalizeDrainState(current) == DrainStateDraining
	case DrainStateActive:
		return normalizeDrainState(current) != DrainStateActive
	default:
		return false
	}
}

func (db *Database) SetDrainState(ctx context.Context, nodeID string, state string) (_ string, err error) {
	if !IsValidDrainState(state) {
		return "", fmt.Errorf("invalid drain state %q", state)
	}

	ctx, finish := startDBQuery(ctx, ClusterMembersTableName, "UPDATE")
	defer func() { finish(err) }()

	member := &ClusterMember{
		NodeID:         nodeID,
		DrainState:     state,
		DrainUpdatedAt: time.Now().Unix(),
	}

	effective, err := opSetDrainState.Invoke(ctx, db, member)
	if err != nil {
		return "", err
	}

	return effective, nil
}

func (db *Database) CountClusterMembers(ctx context.Context) (_ int, err error) {
	ctx, finish := startDBQuery(ctx, ClusterMembersTableName, "SELECT")
	defer func() { finish(err) }()

	count, err := queryCount(ctx, db.reader(), countClusterMembersSQL)
	if err != nil {
		return 0, fmt.Errorf("query failed: %w", err)
	}

	return count, nil
}

// MaxDisplayNameLength bounds the operator-facing name.
const MaxDisplayNameLength = 63

// SetDisplayName sets a cluster member's operator-facing name. The name
// is free text; lookups and destructive operations take the identity.
func (db *Database) SetDisplayName(ctx context.Context, nodeID string, name string) (err error) {
	if len(name) > MaxDisplayNameLength {
		return fmt.Errorf("display name is %d bytes, over the %d-byte limit", len(name), MaxDisplayNameLength)
	}

	ctx, finish := startDBQuery(ctx, ClusterMembersTableName, "UPDATE")
	defer func() { finish(err) }()

	member := &ClusterMember{NodeID: nodeID, DisplayName: name}

	if _, err := opSetDisplayName.Invoke(ctx, db, member); err != nil {
		return err
	}

	return nil
}

type memberEncryptionKeyPayload struct {
	NodeID        pki.NodeID `json:"nodeId"`
	EncryptionKey string     `json:"encryptionKey"`
}

func (db *Database) ClusterMemberEncryptionKeys(ctx context.Context) (_ map[string]string, err error) {
	if errors.Is(db.checkOpSchema(encryptionSchema), ErrMigrationPending) {
		return map[string]string{}, nil
	}

	ctx, finish := startDBQuery(ctx, ClusterMembersTableName, "SELECT")
	defer func() { finish(err) }()

	type row struct{ nodeID, key string }

	rows, err := queryAll(ctx, db.reader(), listMemberEncryptionKeysSQL, func(s scanner) (row, error) {
		var r row

		err := s.Scan(&r.nodeID, &r.key)

		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	keys := make(map[string]string, len(rows))
	for _, r := range rows {
		keys[r.nodeID] = r.key
	}

	return keys, nil
}

func (db *Database) SetClusterMemberEncryptionKey(ctx context.Context, nodeID string, key string) (err error) {
	if len(key) > maxEncryptionKeyLength {
		return fmt.Errorf("encryption key fingerprint is %d bytes, over the %d-byte limit", len(key), maxEncryptionKeyLength)
	}

	ctx, finish := startDBQuery(ctx, ClusterMembersTableName, "UPDATE")
	defer func() { finish(err) }()

	node, err := payloadNodeID(nodeID)
	if err != nil {
		return err
	}

	_, err = opSetMemberEncryptionKey.Invoke(ctx, db, &memberEncryptionKeyPayload{NodeID: node, EncryptionKey: key})

	return err
}

func (db *Database) applySetMemberEncryptionKey(ctx context.Context, p *memberEncryptionKeyPayload) (any, error) {
	if len(p.EncryptionKey) > maxEncryptionKeyLength {
		return nil, invalidCommand(fmt.Errorf("encryption key fingerprint is %d bytes, over the %d-byte limit", len(p.EncryptionKey), maxEncryptionKeyLength))
	}

	res, err := db.runner(ctx).ExecContext(ctx, setMemberEncryptionKeySQL, p.EncryptionKey, string(p.NodeID))
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	rowsAffected, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return nil, ErrNotFound
	}

	return nil, nil
}

func scanClusterMember(row scanner) (ClusterMember, error) {
	var v ClusterMember

	if err := row.Scan(&v.NodeID, &v.AMFPointer, &v.DisplayName, &v.APIAddress, &v.BinaryVersion, &v.DrainState, &v.DrainUpdatedAt); err != nil {
		return ClusterMember{}, err
	}

	return v, nil
}
