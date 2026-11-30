// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package db

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ellanetworks/core/internal/encryption"
)

const (
	EncryptionRootWrapsTableName = "encryption_root_wraps"
	EncryptionKeyringTableName   = "encryption_keyring"
	EncryptionTermsTableName     = "encryption_terms"
)

const encryptionSchema = 32

const (
	getEncryptionKeyringSQL   = "SELECT activeTerm, keyringID, sealed FROM " + EncryptionKeyringTableName + " WHERE id = 1"
	listEncryptionRootWrapSQL = "SELECT fingerprint, keyType, mechanism, wrappedRoot FROM " + EncryptionRootWrapsTableName + " ORDER BY fingerprint"
	listEncryptionTermsSQL    = "SELECT term, upgrade FROM " + EncryptionTermsTableName + " ORDER BY term"
)

type EncryptionKeys struct {
	ActiveTerm uint32
	KeyringID  []byte
	Wraps      []encryption.RootWrap
	Keyring    []byte
	Terms      []uint32
	Upgrades   map[uint32][]byte
}

func (k EncryptionKeys) Initialized() bool {
	return k.ActiveTerm != 0
}

func (db *Database) EncryptionKeys(ctx context.Context) (_ EncryptionKeys, err error) {
	if errors.Is(db.checkOpSchema(encryptionSchema), ErrMigrationPending) {
		return EncryptionKeys{}, nil
	}

	ctx, finish := startDBQuery(ctx, EncryptionKeyringTableName, "SELECT")
	defer func() { finish(err) }()

	tx, err := db.reader().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return EncryptionKeys{}, fmt.Errorf("read the encryption keys: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	return readEncryptionKeys(ctx, tx)
}

func readEncryptionKeys(ctx context.Context, q querier) (EncryptionKeys, error) {
	var k EncryptionKeys

	err := q.QueryRowContext(ctx, getEncryptionKeyringSQL).Scan(&k.ActiveTerm, &k.KeyringID, &k.Keyring)
	if errors.Is(err, sql.ErrNoRows) {
		return EncryptionKeys{}, nil
	}

	if err != nil {
		return EncryptionKeys{}, fmt.Errorf("read the keyring: %w", err)
	}

	k.Wraps, err = queryAll(ctx, q, listEncryptionRootWrapSQL, func(row scanner) (encryption.RootWrap, error) {
		var w encryption.RootWrap

		err := row.Scan(&w.Fingerprint, &w.Type, &w.Mechanism, &w.Wrapped)

		return w, err
	})
	if err != nil {
		return EncryptionKeys{}, fmt.Errorf("read the root key wraps: %w", err)
	}

	type termRow struct {
		term    uint32
		upgrade []byte
	}

	terms, err := queryAll(ctx, q, listEncryptionTermsSQL, func(row scanner) (termRow, error) {
		var t termRow

		err := row.Scan(&t.term, &t.upgrade)

		return t, err
	})
	if err != nil {
		return EncryptionKeys{}, fmt.Errorf("read the data key terms: %w", err)
	}

	k.Upgrades = map[uint32][]byte{}

	for _, t := range terms {
		k.Terms = append(k.Terms, t.term)

		if t.upgrade != nil {
			k.Upgrades[t.term] = t.upgrade
		}
	}

	return k, nil
}

type addRootWrapPayload struct {
	ActiveTerm  uint32 `json:"activeTerm"`
	KeyringSum  []byte `json:"keyringSum"`
	Fingerprint string `json:"fingerprint"`
	KeyType     string `json:"keyType"`
	Mechanism   string `json:"mechanism"`
	WrappedRoot []byte `json:"wrappedRoot"`
}

func (p *addRootWrapPayload) wrap() encryption.RootWrap {
	return encryption.RootWrap{Fingerprint: p.Fingerprint, Type: p.KeyType, Mechanism: p.Mechanism, Wrapped: p.WrappedRoot}
}

func (db *Database) AddRootWrap(ctx context.Context, st EncryptionKeys, w encryption.RootWrap) (err error) {
	ctx, finish := startDBQuery(ctx, EncryptionRootWrapsTableName, "INSERT")
	defer func() { finish(err) }()

	_, err = opAddRootWrap.Invoke(ctx, db, &addRootWrapPayload{
		ActiveTerm: st.ActiveTerm, KeyringSum: KeyringSum(st.Keyring), Fingerprint: w.Fingerprint, KeyType: w.Type,
		Mechanism: w.Mechanism, WrappedRoot: w.Wrapped,
	})

	return err
}

func (db *Database) applyAddRootWrap(ctx context.Context, p *addRootWrapPayload) (any, error) {
	wrap := p.wrap()
	if err := validWrap(wrap); err != nil {
		return nil, invalidCommand(err)
	}

	q := db.runner(ctx)

	st, err := readEncryptionKeys(ctx, q)
	if err != nil {
		return nil, err
	}

	switch {
	case !st.Initialized():
		return nil, invalidCommand(errors.New("the cluster has no encryption keys"))
	case st.ActiveTerm != p.ActiveTerm || !bytes.Equal(KeyringSum(st.Keyring), p.KeyringSum):
		return nil, ErrKeysChanged
	case len(st.Wraps) == 1 && sameWrapKey(st.Wraps[0], wrap):
		return nil, nil
	case len(st.Wraps) != 1:
		return nil, ErrKeyChange
	}

	if _, err := q.ExecContext(ctx, insertEncryptionRootWrapSQL, wrap.Fingerprint, wrap.Type, wrap.Mechanism, wrap.Wrapped); err != nil {
		return nil, fmt.Errorf("add the root key wrap: %w", err)
	}

	return nil, nil
}

var opAddRootWrap = registerChangesetOp("AddRootWrap", (*Database).applyAddRootWrap, AffectsTopic(TopicEncryption), RequireSchema(encryptionSchema))
