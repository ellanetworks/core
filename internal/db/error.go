// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"errors"
	"fmt"

	ellaraft "github.com/ellanetworks/core/internal/raft"
	hraft "github.com/hashicorp/raft"
	"github.com/mattn/go-sqlite3"
)

var (
	ErrAlreadyExists              = errors.New("already exists")
	ErrNotFound                   = errors.New("not found")
	ErrInUse                      = errors.New("in use")
	ErrEmergencyDataNetworkExists = errors.New("another data network serves emergency calls")
	ErrSubscriberNotFound         = fmt.Errorf("subscriber %w", ErrNotFound)
	ErrMSISDNInUse                = errors.New("msisdn is assigned to another subscriber")
	ErrDataNetworkNotFound        = errors.New("data network not found")
	ErrNoMatchingPolicy           = errors.New("no matching policy for slice and DNN")
	ErrDNNNotInSlice              = errors.New("data network not found in slice")
	ErrRestoreInProgress          = errors.New("a restore is already in progress")
	ErrInvalidBackupFile          = errors.New("uploaded file is not a valid SQLite database")
	ErrRestoreBackupAhead         = errors.New("backup state is ahead of the current database state")
	ErrProposeTimeout             = errors.New("raft commit timeout")
	ErrOutcomeUnknown             = ellaraft.ErrOutcomeUnknown
	ErrMigrationPending           = errors.New("schema migration pending")
	ErrSchemaNewerThanBinary      = errors.New("database schema is newer than this binary")
	ErrJoinTokenAlreadyConsumed   = errors.New("join token already consumed")
	ErrJoinTokenNodeMismatch      = errors.New("join token is not registered to this node")
	ErrNodeIdentityBound          = errors.New("node identity is already bound to a different certificate")
	ErrJoinTokenExpired           = errors.New("join token expired")
	ErrUnknownOperation           = errors.New("unknown forwarded operation")
	ErrRetiredOperation           = errors.New("forwarded operation is retired")
	ErrLastPasswordAdmin          = errors.New("the last admin with a password")
	ErrNoPassword                 = errors.New("the user has no password")
	ErrUserLimit                  = errors.New("too many users")
	ErrOIDCDisabled               = errors.New("OIDC is disabled")
	ErrOIDCChanged                = errors.New("the OIDC settings changed")
	ErrNotLinked                  = errors.New("no user is linked to the identity")
	ErrNoUser                     = errors.New("no user has the email")
	ErrAmbiguousEmail             = errors.New("several users have the email in different cases")
	ErrNoRole                     = errors.New("the groups give no role")
	ErrLinkedElsewhere            = errors.New("the user is linked to another identity")
	ErrStateUsed                  = errors.New("the login was already used")
	ErrLinkRequired               = errors.New("the user has a password and must link the account from their profile")
)

func IsUnavailable(err error) bool {
	return errors.Is(err, ErrProposeTimeout) || errors.Is(err, ErrOutcomeUnknown) || errors.Is(err, ErrMigrationPending) || errors.Is(err, ErrStaleDataKey) ||
		errors.Is(err, hraft.ErrNotLeader) || errors.Is(err, hraft.ErrLeadershipLost)
}

func isUniqueNameError(err error) bool {
	var se sqlite3.Error
	if errors.As(err, &se) {
		return se.ExtendedCode == sqlite3.ErrConstraintUnique
	}

	return false
}

func isPrimaryKeyError(err error) bool {
	var se sqlite3.Error
	if errors.As(err, &se) {
		return se.ExtendedCode == sqlite3.ErrConstraintPrimaryKey
	}

	return false
}

func isForeignKeyError(err error) bool {
	var se sqlite3.Error
	if errors.As(err, &se) {
		return se.ExtendedCode == sqlite3.ErrConstraintForeignKey
	}

	return false
}

func isForeignKeyRestrictError(err error) bool {
	var se sqlite3.Error
	if errors.As(err, &se) {
		return se.ExtendedCode == sqlite3.ErrConstraintForeignKey || se.ExtendedCode == sqlite3.ErrConstraintTrigger
	}

	return false
}
