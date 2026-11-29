// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ellanetworks/core/internal/encryption"
)

const (
	keyringStateEnabled = "enabled"
	firstTerm           = 1
	maxFingerprintSize  = 256
	maxKeyMaterialSize  = 64 << 10

	countEncryptionKeyringSQL   = "SELECT COUNT(*) FROM " + EncryptionKeyringTableName
	insertEncryptionRootWrapSQL = "INSERT INTO " + EncryptionRootWrapsTableName + " (fingerprint, keyType, mechanism, wrappedRoot) VALUES (?, ?, ?, ?)"
	insertEncryptionKeyringSQL  = "INSERT INTO " + EncryptionKeyringTableName + " (id, keyringID, activeTerm, sealed, state) VALUES (1, ?, ?, ?, ?)"
	insertEncryptionTermSQL     = "INSERT INTO " + EncryptionTermsTableName + " (term, upgrade, createdAt) VALUES (?, NULL, ?)"
)

var ErrEncryptionInitialized = errors.New("encryption is already initialized")

type ClusterKeys interface {
	CreateKeys(ctx context.Context) (encryption.Sealed, *encryption.Keyring, error)
	KeysCreated(ctx context.Context, sealed encryption.Sealed, keyring *encryption.Keyring)
}

type initializeEncryptionPayload struct {
	Fingerprint string `json:"fingerprint"`
	KeyType     string `json:"keyType"`
	Mechanism   string `json:"mechanism"`
	WrappedRoot []byte `json:"wrappedRoot"`
	KeyringID   []byte `json:"keyringID"`
	Keyring     []byte `json:"keyring"`
}

func (p *initializeEncryptionPayload) validate() error {
	switch {
	case p.Fingerprint == "" || len(p.Fingerprint) > maxFingerprintSize:
		return fmt.Errorf("the cluster key fingerprint is %d bytes, want 1 to %d", len(p.Fingerprint), maxFingerprintSize)
	case p.KeyType == "" || len(p.KeyType) > maxFingerprintSize:
		return errors.New("the cluster key type is empty or too long")
	case p.Mechanism == "" || len(p.Mechanism) > maxFingerprintSize:
		return errors.New("the cluster key mechanism is empty or too long")
	case len(p.WrappedRoot) == 0 || len(p.WrappedRoot) > maxKeyMaterialSize:
		return fmt.Errorf("the wrapped root key is %d bytes", len(p.WrappedRoot))
	case len(p.KeyringID) != encryption.KeyringIDSize:
		return fmt.Errorf("the keyring ID is %d bytes, want %d", len(p.KeyringID), encryption.KeyringIDSize)
	case len(p.Keyring) == 0 || len(p.Keyring) > maxKeyMaterialSize:
		return fmt.Errorf("the sealed keyring is %d bytes", len(p.Keyring))
	}

	return nil
}

func (db *Database) initializeEncryption(ctx context.Context) error {
	if db.clusterKeys == nil {
		return nil
	}

	fresh, err := db.newClusterEncryption(ctx)
	if err != nil || !fresh {
		return err
	}

	sealed, keyring, err := db.clusterKeys.CreateKeys(ctx)
	if err != nil {
		return fmt.Errorf("create the encryption keys: %w", err)
	}

	_, err = opInitializeEncryption.Invoke(ctx, db, &initializeEncryptionPayload{
		Fingerprint: sealed.Wrap.Fingerprint,
		KeyType:     sealed.Wrap.Type,
		Mechanism:   sealed.Wrap.Mechanism,
		WrappedRoot: sealed.Wrap.Wrapped,
		KeyringID:   sealed.KeyringID,
		Keyring:     sealed.Keyring,
	})
	if err != nil {
		keyring.Zeroize()

		return fmt.Errorf("store the encryption keys: %w", err)
	}

	db.clusterKeys.KeysCreated(ctx, sealed, keyring)

	return nil
}

func (db *Database) newClusterEncryption(ctx context.Context) (bool, error) {
	keys, err := db.EncryptionKeys(ctx)
	if err != nil {
		return false, err
	}

	if keys.Initialized() {
		return false, nil
	}

	_, err = db.GetJWTSecret(ctx)
	if err == nil {
		return false, nil
	}

	if !errors.Is(err, ErrNotFound) {
		return false, fmt.Errorf("check for existing data: %w", err)
	}

	if db.raftMemberIDs != nil {
		if ids := db.raftMemberIDs(); len(ids) != 1 || !slices.Contains(ids, db.RaftID()) {
			return false, fmt.Errorf("the cluster has %d members and no data: only the node that forms a cluster initializes its encryption", len(ids))
		}
	}

	if !errors.Is(db.checkOpSchema(encryptionSchema), ErrMigrationPending) {
		return true, nil
	}

	if err := db.CheckPendingMigrations(ctx); err != nil {
		return false, fmt.Errorf("migrate to schema %d before initializing encryption: %w", encryptionSchema, err)
	}

	if errors.Is(db.checkOpSchema(encryptionSchema), ErrMigrationPending) {
		return false, fmt.Errorf("%w: encryption needs schema %d", ErrMigrationPending, encryptionSchema)
	}

	return true, nil
}

func (db *Database) applyInitializeEncryption(ctx context.Context, p *initializeEncryptionPayload) (any, error) {
	if err := p.validate(); err != nil {
		return nil, invalidCommand(err)
	}

	q := db.runner(ctx)

	var keyrings int
	if err := q.QueryRowContext(ctx, countEncryptionKeyringSQL).Scan(&keyrings); err != nil {
		return nil, fmt.Errorf("read the keyring: %w", err)
	}

	if keyrings > 0 {
		return nil, ErrEncryptionInitialized
	}

	if _, err := q.ExecContext(ctx, insertEncryptionRootWrapSQL, p.Fingerprint, p.KeyType, p.Mechanism, p.WrappedRoot); err != nil {
		return nil, fmt.Errorf("insert the root key wrap: %w", err)
	}

	if _, err := q.ExecContext(ctx, insertEncryptionKeyringSQL, p.KeyringID, firstTerm, p.Keyring, keyringStateEnabled); err != nil {
		return nil, fmt.Errorf("insert the keyring: %w", err)
	}

	if _, err := q.ExecContext(ctx, insertEncryptionTermSQL, firstTerm, applyTime(ctx).Unix()); err != nil {
		return nil, fmt.Errorf("insert the first data key term: %w", err)
	}

	return nil, nil
}
